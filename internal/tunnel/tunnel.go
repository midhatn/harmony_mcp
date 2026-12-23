package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Options configures a tunnel session.
type Options struct {
	Provider    string // "none", "ngrok", "cloudflared", "tailscale", "tailscale-serve"
	LocalAddr   string // e.g. "127.0.0.1:8765"
	NgrokDomain string // optional static ngrok domain
}

// Tunnel represents an active external HTTPS tunnel.
type Tunnel interface {
	PublicURL() string
	Provider() string
	Close() error
}

type noopTunnel struct {
	url string
}

func (n *noopTunnel) PublicURL() string { return n.url }
func (n *noopTunnel) Provider() string  { return "none" }
func (n *noopTunnel) Close() error      { return nil }

// Start launches the configured tunnel provider and blocks until the public HTTPS URL is ready.
func Start(ctx context.Context, opts Options) (Tunnel, error) {
	switch strings.ToLower(strings.TrimSpace(opts.Provider)) {
	case "", "none":
		return &noopTunnel{}, nil
	case "ngrok":
		return startNgrok(ctx, opts)
	case "cloudflared":
		return startCloudflared(ctx, opts)
	case "tailscale":
		return startTailscale(ctx, opts)
	case "tailscale-serve":
		return startTailscaleServe(ctx, opts)
	default:
		return nil, fmt.Errorf("unsupported tunnel provider %q", opts.Provider)
	}
}

type procTunnel struct {
	provider  string
	bin       string
	publicURL string
	cmd       *exec.Cmd
	cancel    context.CancelFunc
	waitDone  chan error
	once      sync.Once
}

func watchCmdExit(cmd *exec.Cmd) chan error {
	ch := make(chan error, 1)
	go func() {
		ch <- cmd.Wait()
	}()
	return ch
}

func (p *procTunnel) PublicURL() string { return p.publicURL }
func (p *procTunnel) Provider() string  { return p.provider }
func (p *procTunnel) Close() error {
	var err error
	p.once.Do(func() {
		// Gracefully signal the child first so tailscale/ngrok/cloudflared can tear down routes cleanly.
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Signal(os.Interrupt)
		}
		if p.waitDone != nil {
			select {
			case err = <-p.waitDone:
			case <-time.After(1500 * time.Millisecond):
				if p.cancel != nil {
					p.cancel()
				}
				if p.cmd != nil && p.cmd.Process != nil {
					_ = p.cmd.Process.Kill()
				}
				select {
				case err = <-p.waitDone:
				case <-time.After(2 * time.Second):
				}
			}
		} else {
			if p.cancel != nil {
				p.cancel()
			}
			if p.cmd != nil && p.cmd.Process != nil {
				_ = p.cmd.Process.Kill()
				err = p.cmd.Wait()
			}
		}
		if p.cancel != nil {
			p.cancel()
		}
		// Explicitly tear down Tailscale Serve / Funnel daemon routes so none are left orphaned.
		if p.bin != "" && (p.provider == "tailscale-serve" || p.provider == "tailscale") {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cleanCancel()
			if p.provider == "tailscale-serve" {
				_ = exec.CommandContext(cleanCtx, p.bin, "serve", "--https=443", "off").Run()
			} else {
				_ = exec.CommandContext(cleanCtx, p.bin, "funnel", "--https=443", "off").Run()
			}
		}
	})
	return err
}

// ngrokAddrMatches reports whether an ngrok inspector tunnel's config.addr targets localAddr.
func ngrokAddrMatches(configAddr, localAddr string) bool {
	ca := strings.TrimSpace(configAddr)
	la := strings.TrimSpace(localAddr)
	if ca == "" || la == "" {
		return false
	}
	norm := func(raw string) (host, port string) {
		s := raw
		if !strings.Contains(s, "://") {
			s = "http://" + s
		}
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			h, p, err := net.SplitHostPort(u.Host)
			if err == nil {
				return strings.ToLower(strings.Trim(h, "[]")), p
			}
			return strings.ToLower(strings.Trim(u.Host, "[]")), ""
		}
		h, p, _ := net.SplitHostPort(raw)
		return strings.ToLower(strings.Trim(h, "[]")), p
	}
	ch, cp := norm(ca)
	lh, lp := norm(la)
	if cp == "" || lp == "" || cp != lp {
		return false
	}
	isLoopbackHost := func(h string) bool {
		return h == "" || h == "localhost" || h == "127.0.0.1" || h == "::1"
	}
	if isLoopbackHost(ch) && isLoopbackHost(lh) {
		return true
	}
	return ch == lh
}

func findBinary(name string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), name)
		if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(candidate), ".exe") {
			candidate += ".exe"
		}
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%s binary not found in PATH or beside harmony-mcp", name)
}

func startNgrok(ctx context.Context, opts Options) (Tunnel, error) {
	bin, err := findBinary("ngrok")
	if err != nil {
		return nil, errors.New("ngrok binary not found in PATH — install ngrok or choose another tunnel provider")
	}

	args := []string{"http", "http://" + opts.LocalAddr, "--log=stdout", "--log-format=json"}
	if opts.NgrokDomain != "" {
		args = append(args, "--domain", opts.NgrokDomain)
	}

	procCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(procCtx, bin, args...)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start ngrok: %w", err)
	}
	waitDone := watchCmdExit(cmd)

	urlCh := make(chan string, 1)
	errCh := make(chan string, 4)

	scanNgrok := func(r io.Reader) {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			line := sc.Text()
			var entry map[string]any
			if json.Unmarshal([]byte(line), &entry) == nil {
				if u, ok := entry["url"].(string); ok && strings.HasPrefix(u, "https://") {
					select {
					case urlCh <- strings.TrimRight(u, "/"):
					default:
					}
				}
				if lvl, _ := entry["lvl"].(string); lvl == "eror" || lvl == "crit" {
					if msg, _ := entry["err"].(string); msg != "" {
						select {
						case errCh <- msg:
						default:
						}
					} else if msg, _ := entry["msg"].(string); msg != "" {
						select {
						case errCh <- msg:
						default:
						}
					}
				}
			}
		}
	}
	go scanNgrok(stdout)
	go scanNgrok(stderr)

	// Also poll ngrok's local inspector API as a fallback.
	pollCtx, pollCancel := context.WithTimeout(ctx, 20*time.Second)
	defer pollCancel()
	go func() {
		client := &http.Client{Timeout: 1 * time.Second}
		ticker := time.NewTicker(400 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-ticker.C:
				resp, err := client.Get("http://127.0.0.1:4040/api/tunnels")
				if err != nil {
					continue
				}
				var payload struct {
					Tunnels []struct {
						PublicURL string `json:"public_url"`
						Config    struct {
							Addr string `json:"addr"`
						} `json:"config"`
					} `json:"tunnels"`
				}
				if json.NewDecoder(resp.Body).Decode(&payload) == nil {
					for _, t := range payload.Tunnels {
						if strings.HasPrefix(t.PublicURL, "https://") && ngrokAddrMatches(t.Config.Addr, opts.LocalAddr) {
							select {
							case urlCh <- strings.TrimRight(t.PublicURL, "/"):
							default:
							}
							resp.Body.Close()
							return
						}
					}
				}
				resp.Body.Close()
			}
		}
	}()

	pt := &procTunnel{provider: "ngrok", bin: bin, cmd: cmd, cancel: cancel, waitDone: waitDone}
	select {
	case pubURL := <-urlCh:
		pt.publicURL = pubURL
		return pt, nil
	case errMsg := <-errCh:
		_ = pt.Close()
		return nil, fmt.Errorf("ngrok failed: %s", errMsg)
	case wErr := <-waitDone:
		cancel()
		return nil, fmt.Errorf("ngrok exited prematurely before tunnel became ready: %v", wErr)
	case <-pollCtx.Done():
		_ = pt.Close()
		return nil, errors.New("timed out waiting for ngrok public HTTPS URL (have you run `ngrok config add-authtoken <token>`?)")
	}
}

var tryCloudflareRx = regexp.MustCompile(`https://[a-zA-Z0-9-]+\.trycloudflare\.com`)

func startCloudflared(ctx context.Context, opts Options) (Tunnel, error) {
	bin, err := findBinary("cloudflared")
	if err != nil {
		return nil, errors.New("cloudflared binary not found in PATH or beside harmony-mcp — install cloudflared or use --tunnel tailscale-serve")
	}

	procCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(procCtx, bin, "tunnel", "--url", "http://"+opts.LocalAddr, "--protocol", "http2", "--no-autoupdate")

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start cloudflared: %w", err)
	}
	waitDone := watchCmdExit(cmd)

	var mu sync.Mutex
	var discoveredURL string
	var registered bool
	readyCh := make(chan string, 1)

	scan := func(r io.Reader) {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			line := sc.Text()
			mu.Lock()
			if discoveredURL == "" {
				if match := tryCloudflareRx.FindString(line); match != "" {
					discoveredURL = strings.TrimRight(match, "/")
				}
			}
			if strings.Contains(line, "Registered tunnel connection") {
				registered = true
			}
			if discoveredURL != "" && registered {
				u := discoveredURL
				mu.Unlock()
				select {
				case readyCh <- u:
				default:
				}
				continue
			}
			mu.Unlock()
		}
	}
	go scan(stdout)
	go scan(stderr)

	pt := &procTunnel{provider: "cloudflared", bin: bin, cmd: cmd, cancel: cancel, waitDone: waitDone}
	waitCtx, waitCancel := context.WithTimeout(ctx, 30*time.Second)
	defer waitCancel()

	select {
	case pubURL := <-readyCh:
		pt.publicURL = pubURL
		return pt, nil
	case wErr := <-waitDone:
		cancel()
		return nil, fmt.Errorf("cloudflared exited prematurely before tunnel became ready: %v", wErr)
	case <-waitCtx.Done():
		_ = pt.Close()
		return nil, errors.New("timed out waiting for cloudflared tunnel edge connection")
	}
}

var (
	tsURLRx      = regexp.MustCompile(`https://[a-zA-Z0-9.-]+\.ts\.net`)
	tsActivateRx = regexp.MustCompile(`https://login\.tailscale\.com/\S+`)
)

func findTailscaleBinary() (string, error) {
	bin, err := findBinary("tailscale")
	if err != nil && runtime.GOOS == "windows" {
		if _, statErr := os.Stat(`C:\Program Files\Tailscale\tailscale.exe`); statErr == nil {
			bin = `C:\Program Files\Tailscale\tailscale.exe`
			err = nil
		}
	}
	if err != nil {
		return "", errors.New("tailscale binary not found in PATH or C:\\Program Files\\Tailscale — install Tailscale first")
	}
	return bin, nil
}

// DetectTailscaleDNSName queries `tailscale status --json` and returns https://<node>.<tailnet>.ts.net if active.
func DetectTailscaleDNSName(ctx context.Context) string {
	bin, err := findTailscaleBinary()
	if err != nil {
		return ""
	}
	qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(qCtx, bin, "status", "--json").Output()
	if err != nil {
		return ""
	}
	var st struct {
		BackendState string `json:"BackendState"`
		Self         struct {
			DNSName string `json:"DNSName"`
		} `json:"Self"`
	}
	if json.Unmarshal(out, &st) != nil || st.BackendState != "Running" {
		return ""
	}
	dns := strings.TrimRight(strings.TrimSpace(st.Self.DNSName), ".")
	if dns == "" || !strings.HasSuffix(dns, ".ts.net") {
		return ""
	}
	return "https://" + dns
}

func startTailscaleServe(ctx context.Context, opts Options) (Tunnel, error) {
	bin, err := findTailscaleBinary()
	if err != nil {
		return nil, err
	}

	procCtx, cancel := context.WithCancel(context.Background())
	// Private tailnet-only HTTPS via `tailscale serve` (never publicly exposed to the internet).
	cmd := exec.CommandContext(procCtx, bin, "serve", "--https=443", "http://"+opts.LocalAddr)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start tailscale serve: %w", err)
	}
	waitDone := watchCmdExit(cmd)

	urlCh := make(chan string, 1)
	errCh := make(chan string, 2)
	scan := func(r io.Reader) {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			line := sc.Text()
			if match := tsURLRx.FindString(line); match != "" {
				select {
				case urlCh <- strings.TrimRight(match, "/"):
				default:
				}
			}
			if act := tsActivateRx.FindString(line); act != "" {
				select {
				case errCh <- "Tailscale Serve is not enabled on your tailnet yet. Open this URL to enable it, then retry: " + act:
				default:
				}
			}
		}
	}
	go scan(stdout)
	go scan(stderr)

	pt := &procTunnel{provider: "tailscale-serve", bin: bin, cmd: cmd, cancel: cancel, waitDone: waitDone}
	waitCtx, waitCancel := context.WithTimeout(ctx, 20*time.Second)
	defer waitCancel()

	// Fallback check via `tailscale status --json` after brief startup delay in case CLI output is terse.
	go func() {
		select {
		case <-time.After(1500 * time.Millisecond):
			if u := DetectTailscaleDNSName(waitCtx); u != "" {
				select {
				case urlCh <- u:
				default:
				}
			}
		case <-waitCtx.Done():
		}
	}()

	select {
	case pubURL := <-urlCh:
		pt.publicURL = pubURL
		return pt, nil
	case msg := <-errCh:
		_ = pt.Close()
		return nil, errors.New(msg)
	case wErr := <-waitDone:
		cancel()
		return nil, fmt.Errorf("tailscale serve exited prematurely: %v", wErr)
	case <-waitCtx.Done():
		_ = pt.Close()
		return nil, errors.New("timed out waiting for tailscale serve URL (ensure Tailscale is signed in and HTTPS certs are enabled on your tailnet)")
	}
}

func startTailscale(ctx context.Context, opts Options) (Tunnel, error) {
	bin, err := findTailscaleBinary()
	if err != nil {
		return nil, err
	}

	procCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(procCtx, bin, "funnel", "http://"+opts.LocalAddr)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start tailscale funnel: %w", err)
	}
	waitDone := watchCmdExit(cmd)

	urlCh := make(chan string, 1)
	errCh := make(chan string, 2)
	scan := func(r io.Reader) {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			line := sc.Text()
			if match := tsURLRx.FindString(line); match != "" {
				select {
				case urlCh <- strings.TrimRight(match, "/"):
				default:
				}
			}
			if act := tsActivateRx.FindString(line); act != "" {
				select {
				case errCh <- "Tailscale Funnel is not enabled on your tailnet yet. Open this URL to enable it, then retry: " + act:
				default:
				}
			}
		}
	}
	go scan(stdout)
	go scan(stderr)

	pt := &procTunnel{provider: "tailscale", bin: bin, cmd: cmd, cancel: cancel, waitDone: waitDone}
	waitCtx, waitCancel := context.WithTimeout(ctx, 25*time.Second)
	defer waitCancel()

	select {
	case pubURL := <-urlCh:
		pt.publicURL = pubURL
		return pt, nil
	case msg := <-errCh:
		_ = pt.Close()
		return nil, errors.New(msg)
	case wErr := <-waitDone:
		cancel()
		return nil, fmt.Errorf("tailscale funnel exited prematurely: %v", wErr)
	case <-waitCtx.Done():
		_ = pt.Close()
		return nil, errors.New("timed out waiting for tailscale funnel URL (ensure Tailscale is signed in and Funnel is enabled)")
	}
}
