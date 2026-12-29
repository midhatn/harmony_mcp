package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/midhatn/harmony_mcp/internal/auth"
	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/hub"
	"github.com/midhatn/harmony_mcp/internal/lan"
	"github.com/midhatn/harmony_mcp/internal/overlay"
	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/internal/server"
	"github.com/midhatn/harmony_mcp/internal/service"
	"github.com/midhatn/harmony_mcp/internal/tray"
	"github.com/midhatn/harmony_mcp/internal/tunnel"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	var err error
	switch os.Args[1] {
	case "start":
		err = cmdStart(os.Args[2:])
	case "init":
		err = cmdInit(os.Args[2:])
	case "doctor":
		err = cmdDoctor(os.Args[2:])
	case "service":
		err = cmdService(os.Args[2:])
	case "revoke":
		err = cmdRevoke(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Printf("harmony-mcp %s (%s/%s, %s)\n", server.Version, runtime.GOOS, runtime.GOARCH, runtime.Version())
		return
	case "help", "-h", "--help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "Unknown command %q\n\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`harmony-mcp — Zero-Cloud Computer-Use & Universal MCP Hub for Harmony (@me -> @pc/@mac/@server) & MCP Clients

Usage:
  harmony-mcp <command> [flags]

Commands:
  start      Start the MCP server (LAN TLS + mDNS + QR, Tailscale Serve, Tunnel, or Stdio)
  service    Install, uninstall, or check status of user-level autostart daemon
  init       Generate a default config.yaml file
  doctor     Run diagnostics (OS, DPI, shell, tunnels, config, OAuth store)
  revoke     Revoke all paired OAuth clients and active tokens
  version    Print version information

Quickstart (Zero-Cloud Private Wi-Fi LAN + mDNS + QR Pairing):
  harmony-mcp start --lan --tray

Quickstart (Private Tailscale Tailnet HTTPS — zero public internet exposure):
  harmony-mcp start --tunnel tailscale-serve --tray

Quickstart (Headless Linux / WSL2 / macOS Dev Server):
  harmony-mcp start --headless --tunnel tailscale-serve

Quickstart (Local Stdio — Gemini CLI / Claude Desktop / Cursor / Antigravity):
  harmony-mcp start --transport stdio
`)
}

func cmdStart(args []string) error {
	fs := flag.NewFlagSet("start", flag.ExitOnError)
	cfgPath := fs.String("config", "", "Path to config.yaml")
	transport := fs.String("transport", "http", "Transport mode: http (Harmony / remote) or stdio (local CLI/IDE)")
	host := fs.String("host", "", "Local bind host (default 127.0.0.1, or 0.0.0.0 when --lan is set)")
	port := fs.Int("port", 0, "Local listen port (default 8765)")
	lanMode := fs.Bool("lan", false, "Enable zero-cloud private LAN HTTPS (self-signed ECDSA TLS + _mcp._tcp mDNS + QR pairing)")
	tlsMode := fs.Bool("tls", false, "Enable self-signed ECDSA P-256 LAN TLS and embed cert_sha256=<hex> in the harmony-mcp://pair URI/QR for Android TOFU pinning")
	tlsEphemeral := fs.Bool("tls-ephemeral", false, "Generate an ephemeral in-memory ECDSA P-256 TLS certificate instead of persisting to disk")
	handle := fs.String("handle", "", "Harmony handle for QR pairing (default: pc on Windows, mac on macOS, server on Linux/headless)")
	headless := fs.Bool("headless", false, "Run in headless mode (hide desktop GUI/window tools, disable overlay & tray)")
	stateful := fs.Bool("stateful", false, "Enable stateful MCP HTTP sessions on /mcp (default stateless)")
	hubConfig := fs.String("hub-config", "", "Comma-separated path(s) to standard mcpServers JSON file(s) for embedded stdio MCP Hub")
	tunnelProv := fs.String("tunnel", "", "HTTPS tunnel provider: none, tailscale-serve (private tailnet), tailscale (Funnel), ngrok, or cloudflared")
	ngrokDomain := fs.String("ngrok-domain", "", "Optional static ngrok domain")
	publicURL := fs.String("public-url", "", "External HTTPS base URL (when using your own tunnel/proxy)")
	profile := fs.String("profile", "", "Permission profile: full, balanced, or readonly")
	passphrase := fs.String("passphrase", "", "Optional consent passphrase (overrides random Pairing PIN)")
	noOverlay := fs.Bool("no-overlay", false, "Disable the glowing screen-edge overlay during GUI control")
	noSmoothMouse := fs.Bool("no-smooth-mouse", false, "Disable smooth eased mouse animation (teleport cursor instantly)")
	enableTray := fs.Bool("tray", false, "Show a Windows system tray icon with Pause/Dashboard/Copy/Quit controls")
	quranDB := fs.String("quran-db", "", "Path to local offline canonical Quran corpus (Tanzil Uthmani UTF-8/XML or HQUR v1 .q4qr pack)")
	_ = fs.Parse(args)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if *lanMode {
		cfg.Server.LAN = true
	}
	if *tlsMode {
		cfg.Server.TLS = true
	}
	if *tlsEphemeral {
		cfg.Server.TLSEphemeral = true
		cfg.Server.TLS = true
	}
	if *headless {
		cfg.Server.Headless = true
	}
	// Auto-detect headless Linux/WSL2 servers when neither X11 nor Wayland display is set.
	if !cfg.Server.Headless && runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		cfg.Server.Headless = true
	}
	if *stateful {
		cfg.Server.Stateful = true
	}
	if *handle != "" {
		cfg.Server.Handle = strings.TrimPrefix(strings.TrimSpace(*handle), "@")
	} else if cfg.Server.Headless && cfg.Server.Handle == "pc" {
		cfg.Server.Handle = "server"
	}
	if *host != "" {
		cfg.Server.Host = *host
	} else if (cfg.Server.LAN || cfg.Server.TLS) && cfg.Server.Host == "127.0.0.1" {
		cfg.Server.Host = "0.0.0.0"
	}
	if *port > 0 {
		cfg.Server.Port = *port
	}
	if *tunnelProv != "" {
		cfg.Tunnel.Provider = strings.ToLower(strings.TrimSpace(*tunnelProv))
	}
	if *ngrokDomain != "" {
		cfg.Tunnel.NgrokDomain = *ngrokDomain
	}
	if *publicURL != "" {
		cfg.Server.PublicURL = strings.TrimRight(strings.TrimSpace(*publicURL), "/")
	}
	if *profile != "" {
		cfg.Policy.Profile = strings.ToLower(strings.TrimSpace(*profile))
	}
	if *passphrase != "" {
		cfg.Auth.Passphrase = *passphrase
	}
	if strings.TrimSpace(*quranDB) != "" {
		cfg.Quran.DBPath = strings.TrimSpace(*quranDB)
	}
	if *noOverlay || cfg.Server.Headless {
		f := false
		cfg.UI.OverlayEnabled = &f
	}
	if *noSmoothMouse {
		f := false
		cfg.UI.SmoothMouse = &f
	}
	if *enableTray && !cfg.Server.Headless {
		t := true
		cfg.UI.TrayEnabled = &t
	}
	if cfg.Server.Headless {
		f := false
		cfg.UI.TrayEnabled = &f
	}

	var extraHubFiles []string
	if strings.TrimSpace(*hubConfig) != "" {
		for _, p := range strings.Split(*hubConfig, ",") {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				extraHubFiles = append(extraHubFiles, trimmed)
			}
		}
	}
	cfg.Hub, err = hub.MergeConfigFiles(cfg.Hub, extraHubFiles)
	if err != nil {
		return err
	}

	if err := cfg.Validate(); err != nil {
		return err
	}

	plat := platform.New()
	defer plat.Close()
	defer plat.Close()
	if !cfg.Server.Headless {
		_ = plat.InitDPI()
		plat.SetSmoothMouse(cfg.UI.SmoothMouseActive())
	}

	pol, err := policy.New(cfg.Policy)
	if err != nil {
		return err
	}
	defer pol.Close()

	ov := overlay.New(overlay.Options{
		Enabled:         cfg.UI.OverlayActive() && !cfg.Server.Headless,
		HideInCapture:   cfg.UI.HideOverlayInCapture,
		BorderColorHex:  cfg.UI.BorderColor,
		BorderThickness: cfg.UI.BorderThickness,
		IdleHideAfter:   time.Duration(cfg.UI.IdleHideSec) * time.Second,
	})
	defer ov.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	events := server.NewEventBroker()
	tracker := tools.NewExecutionTracker()
	defer tracker.Close()
	tracker.SetOnCountChange(func(count int) {
		events.PublishActiveJobs(count)
	})

	onActivity := func(toolName, label string) {
		events.PublishActivity(toolName, label)
		if cfg.Server.Headless {
			return
		}
		if toolName == "notify" {
			ov.Hide()
			return
		}
		if cfg.UI.OverlayMode == "all" || tools.IsGUITool(toolName) {
			ov.Pulse(label)
		} else {
			ov.Extend(label)
		}
	}

	mode := strings.ToLower(strings.TrimSpace(*transport))

	var hubMgr *hub.Manager
	if cfg.Hub.IsEnabled() && len(cfg.Hub.Servers) > 0 {
		hubMgr = hub.NewManager(hub.Options{
			Config:     cfg.Hub,
			Policy:     pol,
			Transport:  mode,
			Version:    server.Version,
			OnActivity: onActivity,
		})
		defer hubMgr.Close()
		hubMgr.WarmEager(ctx)
	}

	hbInterval := time.Duration(cfg.Server.ProgressHeartbeatSec) * time.Second
	mcpSrv := server.NewMCPServer(tools.Dependencies{
		Policy:                    pol,
		Platform:                  plat,
		Transport:                 mode,
		PublicURL:                 cfg.Server.PublicURL,
		QuranDBPath:               cfg.Quran.DBPath,
		Headless:                  cfg.Server.Headless,
		ProgressHeartbeatInterval: hbInterval,
		Tracker:                   tracker,
		OnActivity:                onActivity,
	}, hubMgr)

	if mode == "stdio" {
		return server.RunStdio(ctx, mcpSrv)
	}
	if mode != "http" {
		return fmt.Errorf("unsupported --transport %q: must be http or stdio", mode)
	}

	dataDir, err := config.DataDir()
	if err != nil {
		return err
	}
	authStore, err := auth.NewStore(filepath.Join(dataDir, "oauth_state.dat"))
	if err != nil {
		return err
	}
	authSrv, err := auth.NewServer(auth.Options{
		Config:        cfg.Auth,
		PolicyProfile: cfg.Policy.Profile,
		PublicURL:     cfg.Server.PublicURL,
		Store:         authStore,
	})
	if err != nil {
		return err
	}

	rawLn, err := net.Listen("tcp", cfg.ListenAddr())
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ListenAddr(), err)
	}

	listenPort := cfg.Server.Port
	if tcpAddr, ok := rawLn.Addr().(*net.TCPAddr); ok {
		listenPort = tcpAddr.Port
	}

	var (
		ln           net.Listener = rawLn
		lanURL       string
		tlsFP        string
		tlsSHA256    string
		tailscaleURL string
		mdnsAdv      *lan.MDNSAdvertiser
		scheme       = "http"
	)

	if cfg.Server.LAN || cfg.Server.TLS {
		certDir := dataDir
		if cfg.Server.TLSEphemeral {
			certDir = ""
		}
		tlsCert, fp, certHex, certErr := lan.EnsureSelfSignedCertWithHex(certDir, nil)
		if certErr != nil {
			_ = rawLn.Close()
			return fmt.Errorf("LAN TLS certificate: %w", certErr)
		}
		tlsFP = fp
		tlsSHA256 = certHex
		scheme = "https"
		ln = tls.NewListener(rawLn, &tls.Config{
			Certificates: []tls.Certificate{tlsCert},
			MinVersion:   tls.VersionTLS12,
		})
		primaryIP := lan.PrimaryLANIP()
		lanURL = fmt.Sprintf("https://%s:%d", primaryIP, listenPort)
		// Opportunistically detect Tailscale MagicDNS for seamless off-LAN roaming in QR/mDNS.
		if tsDNS := tunnel.DetectTailscaleDNSName(ctx); tsDNS != "" {
			tailscaleURL = tsDNS
		}
	}

	allowLAN := cfg.Server.LAN || cfg.Server.TLS
	allowTailnet := cfg.Tunnel.Provider == "tailscale-serve" || cfg.Tunnel.Provider == "tailscale" || tailscaleURL != ""

	httpOpts := server.HTTPOptions{
		AllowLAN:        allowLAN,
		AllowTailnet:    allowTailnet,
		Stateful:        cfg.Server.Stateful,
		StreamKeepAlive: hbInterval,
		LANURL:          lanURL,
		TailscaleURL:    tailscaleURL,
		TLSFingerprint:  tlsFP,
		TLSCertSHA256:   tlsSHA256,
		Handle:          cfg.Server.Handle,
		Headless:        cfg.Server.Headless,
		Hub:             hubMgr,
		Events:          events,
		Tracker:         tracker,
		OnCancelAll: func() {
			ov.Hide()
		},
	}

	// Start tunnel BEFORE building handler options if needed so TailscaleURL is known for QR/mDNS.
	// When --lan/--tls HTTPS is also enabled, open a dedicated loopback plain-HTTP listener for the
	// tunnel so TLS LAN access and plain-HTTP tunnel forwarding work cleanly side by side.
	var (
		activeTunnel tunnel.Tunnel
		tunnelLn     net.Listener
	)
	if cfg.Tunnel.Provider != "none" {
		tunnelPort := listenPort
		if cfg.Server.LAN || cfg.Server.TLS {
			tLn, tLnErr := net.Listen("tcp", "127.0.0.1:0")
			if tLnErr != nil {
				_ = ln.Close()
				return fmt.Errorf("listen for tunnel loopback HTTP target: %w", tLnErr)
			}
			tunnelLn = tLn
			if tcpAddr, ok := tunnelLn.Addr().(*net.TCPAddr); ok {
				tunnelPort = tcpAddr.Port
			}
			fmt.Printf("Using dedicated loopback HTTP listener 127.0.0.1:%d for --tunnel alongside LAN TLS on :%d.\n", tunnelPort, listenPort)
		}
		localTarget := fmt.Sprintf("127.0.0.1:%d", tunnelPort)
		fmt.Printf("Starting %s tunnel to %s...\n", cfg.Tunnel.Provider, localTarget)
		t, tErr := tunnel.Start(ctx, tunnel.Options{
			Provider:    cfg.Tunnel.Provider,
			LocalAddr:   localTarget,
			NgrokDomain: cfg.Tunnel.NgrokDomain,
		})
		if tErr != nil {
			if tunnelLn != nil {
				_ = tunnelLn.Close()
			}
			_ = ln.Close()
			return tErr
		}
		activeTunnel = t
		defer activeTunnel.Close()
		if t.PublicURL() != "" {
			if cfg.Server.PublicURL == "" {
				authSrv.SetPublicURL(t.PublicURL())
			}
			if strings.Contains(t.PublicURL(), ".ts.net") {
				tailscaleURL = t.PublicURL()
				httpOpts.TailscaleURL = tailscaleURL
			}
		}
	}

	if cfg.Server.LAN {
		hostName, _ := os.Hostname()
		if hostName == "" {
			hostName = "harmony-mcp"
		}
		txt := []string{
			"v=1",
			"name=" + hostName,
			"handle=" + cfg.Server.Handle,
			"path=/mcp",
			"tls=1",
			"fp=" + tlsFP,
			"cert_sha256=" + tlsSHA256,
		}
		if tailscaleURL != "" {
			txt = append(txt, "ts="+tailscaleURL+"/mcp")
		}
		if adv, mErr := lan.StartMDNS(lan.MDNSOptions{
			InstanceName: "harmony-" + cfg.Server.Handle + "-" + strings.Split(hostName, ".")[0],
			HostName:     strings.Split(hostName, ".")[0],
			Port:         listenPort,
			IPs:          lan.PrivateLANIPs(),
			TXT:          txt,
		}); mErr == nil {
			mdnsAdv = adv
			defer mdnsAdv.Close()
		}
	}

	httpSrv := &http.Server{
		Handler:           server.NewHTTPHandlerWithOptions(mcpSrv, authSrv, pol, httpOpts),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	errCh := make(chan error, 2)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	if tunnelLn != nil {
		go func() {
			if err := httpSrv.Serve(tunnelLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	var trayIcon tray.Tray
	pol.SetOnPauseChange(func(paused bool) {
		events.PublishPause(paused)
		if trayIcon != nil {
			trayIcon.Refresh()
		}
	})

	pairPrimaryURL := lanURL
	if pairPrimaryURL == "" {
		pairPrimaryURL = tailscaleURL
	}
	if pairPrimaryURL == "" {
		pairPrimaryURL = authSrv.PublicURL()
	}
	if pairPrimaryURL == "" {
		pairPrimaryURL = fmt.Sprintf("%s://127.0.0.1:%d", scheme, listenPort)
	}

	printBanner(cfg, scheme, listenPort, authSrv, pairPrimaryURL, lanURL, tailscaleURL, tlsFP, tlsSHA256, hubMgr)

	if cfg.UI.TrayActive() && !cfg.Server.Headless {
		dashURL := fmt.Sprintf("%s://127.0.0.1:%d/ui", scheme, listenPort)
		trayIcon = tray.New(tray.Callbacks{
			IsPaused: pol.Paused,
			TogglePause: func() bool {
				next := !pol.Paused()
				pol.SetPaused(next)
				return next
			},
			OpenDashboard: func() {
				_ = plat.LaunchApp(context.Background(), dashURL, "", "")
			},
			CopyMCPURL: func() {
				_ = plat.ClipboardSet(context.Background(), strings.TrimRight(pairPrimaryURL, "/")+"/mcp")
			},
			CopyPIN: func() {
				pin, isPass := authSrv.PairingSecret()
				if !isPass && pin != "" {
					_ = plat.ClipboardSet(context.Background(), pin)
				}
			},
			CopyPairURI: func() {
				pin, isPass := authSrv.PairingSecret()
				if isPass {
					pin = ""
				}
				uri := lan.BuildPairURI(lan.PairURIParams{
					URL:          pairPrimaryURL,
					PIN:          pin,
					Fingerprint:  tlsFP,
					CertSHA256:   tlsSHA256,
					Handle:       cfg.Server.Handle,
					TailscaleURL: tailscaleURL,
				})
				_ = plat.ClipboardSet(context.Background(), uri)
			},
			Quit: stop,
		})
		defer trayIcon.Close()
	}

	select {
	case <-ctx.Done():
		fmt.Println("\nShutting down harmony-mcp...")
		tracker.CancelAll()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	case serveErr := <-errCh:
		return serveErr
	}
}

func printBanner(cfg *config.Config, scheme string, port int, authSrv *auth.Server, primaryURL, lanURL, tsURL, tlsFP, tlsSHA256 string, hubMgr *hub.Manager) {
	pub := authSrv.PublicURL()
	pin, isPass := authSrv.PairingSecret()
	hostName, _ := os.Hostname()

	modeDesc := "localhost-only"
	if cfg.Server.LAN {
		modeDesc = "zero-cloud LAN HTTPS + _mcp._tcp mDNS"
	} else if cfg.Server.TLS {
		modeDesc = "LAN TOFU HTTPS (--tls)"
	} else if cfg.Tunnel.Provider == "tailscale-serve" {
		modeDesc = "private Tailscale Serve (tailnet-only)"
	} else if cfg.Tunnel.Provider != "none" {
		modeDesc = "tunnel (" + cfg.Tunnel.Provider + ")"
	}
	if cfg.Server.Headless {
		modeDesc += " [headless]"
	}

	fmt.Println()
	fmt.Printf("  harmony-mcp %s (@%s) — %s\n", server.Version, cfg.Server.Handle, modeDesc)
	fmt.Println("  ──────────────────────────────────────────────────────────")
	fmt.Printf("  Policy Profile  : %s\n", cfg.Policy.Profile)
	fmt.Printf("  Local Dashboard : %s://127.0.0.1:%d/ui\n", scheme, port)
	if lanURL != "" {
		fmt.Printf("  LAN MCP URL     : %s/mcp\n", lanURL)
		fmt.Printf("  LAN TLS SHA-256 : %s\n", tlsFP)
		if tlsSHA256 != "" {
			fmt.Printf("  TOFU cert_sha256: %s\n", tlsSHA256)
		}
	}
	if tsURL != "" {
		fmt.Printf("  Tailnet MCP URL : %s/mcp\n", tsURL)
	} else if pub != "" {
		fmt.Printf("  Public MCP URL  : %s/mcp\n", pub)
	} else if lanURL == "" {
		fmt.Printf("  Local MCP URL   : %s://127.0.0.1:%d/mcp (pass --lan, --tls, or --tunnel tailscale-serve for Harmony)\n", scheme, port)
	}
	if isPass {
		fmt.Println("  Auth Gate       : Custom passphrase (from config/flag)")
	} else {
		fmt.Printf("  Pairing PIN     : %s  (single-use for /oauth/pair or OAuth consent)\n", pin)
	}
	if hubMgr != nil && hubMgr.ServerCount() > 0 {
		var names []string
		for _, s := range hubMgr.ListServers() {
			names = append(names, s.Name)
		}
		fmt.Printf("  Stdio MCP Hub   : %d servers (%s) via /mcp & /mcp/s/{name}\n", len(names), strings.Join(names, ", "))
	}
	if cfg.Policy.AuditLogPath != "" {
		fmt.Printf("  Audit Log       : %s\n", cfg.Policy.AuditLogPath)
	}
	fmt.Println("  ──────────────────────────────────────────────────────────")

	if !isPass && (cfg.Server.LAN || cfg.Server.TLS || tsURL != "" || pub != "") {
		pairURI := lan.BuildPairURI(lan.PairURIParams{
			URL:          primaryURL,
			PIN:          pin,
			Fingerprint:  tlsFP,
			CertSHA256:   tlsSHA256,
			Handle:       cfg.Server.Handle,
			TailscaleURL: tsURL,
			Name:         hostName,
		})
		fmt.Println("  Scan with Harmony Android (@me) to pair in 1 tap:")
		if qrText, err := lan.RenderTerminalQR(pairURI); err == nil {
			fmt.Print(qrText)
		}
		fmt.Printf("  Pair URI: %s\n", pairURI)
	}
	fmt.Println("  Press Ctrl+C to stop (instant kill-switch).")
	fmt.Println()
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	output := fs.String("output", "", "Output config path (default: %LOCALAPPDATA%\\harmony-mcp\\config.yaml)")
	force := fs.Bool("force", false, "Overwrite existing config file")
	_ = fs.Parse(args)

	target := *output
	if target == "" {
		p, err := config.DefaultConfigPath()
		if err != nil {
			return err
		}
		target = p
	}
	if !*force {
		if _, err := os.Stat(target); err == nil {
			return fmt.Errorf("config already exists at %s (pass --force to overwrite)", target)
		}
	}
	if err := config.Save(target, config.DefaultConfig()); err != nil {
		return err
	}
	fmt.Printf("Created default configuration at %s\n", target)
	return nil
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	cfgPath := fs.String("config", "", "Path to config.yaml")
	_ = fs.Parse(args)

	fmt.Printf("harmony-mcp doctor (%s/%s)\n", runtime.GOOS, runtime.GOARCH)
	fmt.Println("────────────────────────────────────────")

	plat := platform.New()
	defer plat.Close()
	if err := plat.InitDPI(); err != nil {
		fmt.Printf("[WARN] DPI awareness: %v\n", err)
	} else {
		fmt.Println("[OK]   DPI awareness initialized")
	}

	info, err := plat.SystemInfo(context.Background())
	if err != nil {
		fmt.Printf("[FAIL] System info: %v\n", err)
	} else {
		fmt.Printf("[OK]   Host: %s (%d CPUs, %d MB RAM, LAN IP: %s)\n", info.Hostname, info.NumCPU, info.TotalMemoryMB, lan.PrimaryLANIP())
	}

	if _, err := plat.ClipboardGet(context.Background()); err != nil {
		fmt.Printf("[WARN] Clipboard access: %v (expected in headless mode)\n", err)
	} else {
		fmt.Println("[OK]   Clipboard accessible")
	}

	shellCandidates := []string{"bash", "sh", "zsh"}
	if runtime.GOOS == "windows" {
		shellCandidates = []string{"pwsh", "powershell.exe", "cmd.exe"}
	}
	for _, shellBin := range shellCandidates {
		if p, err := exec.LookPath(shellBin); err == nil {
			fmt.Printf("[OK]   Shell available: %s (%s)\n", shellBin, p)
		}
	}

	foundTunnel := false
	for _, tBin := range []string{"tailscale", "ngrok", "cloudflared"} {
		if p, err := exec.LookPath(tBin); err == nil {
			fmt.Printf("[OK]   Tunnel available: %s (%s)\n", tBin, p)
			foundTunnel = true
		}
	}
	if !foundTunnel {
		fmt.Println("[INFO] No tunnel CLI found (use --lan for direct Wi-Fi HTTPS + mDNS, or install Tailscale for tailscale-serve)")
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Printf("[FAIL] Config: %v\n", err)
	} else {
		fmt.Printf("[OK]   Config valid (handle=@%s, profile=%s, listen=%s, hub_servers=%d)\n",
			cfg.Server.Handle, cfg.Policy.Profile, cfg.ListenAddr(), len(cfg.Hub.Servers))
	}

	if dir, err := config.DataDir(); err == nil {
		if st, err := auth.NewStore(filepath.Join(dir, "oauth_state.dat")); err == nil {
			c, a, r := st.Stats()
			fmt.Printf("[OK]   OAuth store: %d clients, %d access tokens, %d refresh tokens\n", c, a, r)
		}
	}
	if svcEnv, err := service.DefaultEnv(); err == nil {
		mgr := service.NewManager(svcEnv)
		if st, sErr := mgr.Status(context.Background(), service.Spec{}, service.BackendAuto); sErr == nil {
			state := "not installed"
			if st.Installed {
				state = fmt.Sprintf("installed (%s, %s)", st.Backend, st.Detail)
			}
			fmt.Printf("[INFO] Autostart service: %s\n", state)
		}
	}
	return nil
}

func printServiceUsage() {
	fmt.Print(`Manage the user-level harmony-mcp autostart daemon (no admin/root required).

Usage:
  harmony-mcp service <install|uninstall|status> [flags]

Backends (auto-selected per OS):
  Linux   : ~/.config/systemd/user/harmony-mcp.service (systemd --user)
  macOS   : ~/Library/LaunchAgents/com.harmony.mcp.plist (launchd)
  Windows : User-level Task Scheduler (LeastPrivilege) or %APPDATA% Startup script

Examples:
  harmony-mcp service install --lan --tray
  harmony-mcp service install --headless --tunnel tailscale-serve
  harmony-mcp service install --dry-run --lan
  harmony-mcp service status
  harmony-mcp service uninstall
`)
}

func cmdService(args []string) error {
	if len(args) < 1 {
		printServiceUsage()
		return errors.New("service subcommand required: install, uninstall, or status")
	}

	sub := strings.ToLower(strings.TrimSpace(args[0]))
	if sub == "help" || sub == "-h" || sub == "--help" {
		printServiceUsage()
		return nil
	}

	env, err := service.DefaultEnv()
	if err != nil {
		return err
	}
	mgr := service.NewManager(env)

	switch sub {
	case "install":
		fs := flag.NewFlagSet("service install", flag.ExitOnError)
		cfgPath := fs.String("config", "", "Path to config.yaml")
		lanMode := fs.Bool("lan", false, "Enable --lan in the autostart service")
		tlsMode := fs.Bool("tls", false, "Enable --tls in the autostart service")
		tunnelProv := fs.String("tunnel", "", "Tunnel provider: none, tailscale-serve, tailscale, ngrok, or cloudflared")
		handle := fs.String("handle", "", "Harmony handle (pc, mac, or server)")
		host := fs.String("host", "", "Local bind host")
		port := fs.Int("port", 0, "Local listen port")
		profile := fs.String("profile", "", "Permission profile: full, balanced, or readonly")
		headless := fs.Bool("headless", false, "Run the service in --headless mode")
		stateful := fs.Bool("stateful", false, "Enable --stateful Streamable HTTP sessions")
		trayMode := fs.Bool("tray", false, "Enable desktop system tray icon (--tray)")
		hubConfig := fs.String("hub-config", "", "Comma-separated path(s) to mcpServers JSON file(s)")
		quranDB := fs.String("quran-db", "", "Path to offline canonical Quran corpus")
		backend := fs.String("backend", service.BackendAuto, "Service backend override: auto, systemd, launchd, schtasks, or startup")
		dryRun := fs.Bool("dry-run", false, "Render the service file and print target path without installing")
		_ = fs.Parse(args[1:])

		exePath, err := os.Executable()
		if err != nil {
			return fmt.Errorf("resolve executable path: %w", err)
		}
		if resolved, rErr := filepath.EvalSymlinks(exePath); rErr == nil {
			exePath = resolved
		}
		absCfg := strings.TrimSpace(*cfgPath)
		if absCfg != "" {
			if p, pErr := filepath.Abs(absCfg); pErr == nil {
				absCfg = p
			}
		}
		absQuran := strings.TrimSpace(*quranDB)
		if absQuran != "" {
			if p, pErr := filepath.Abs(absQuran); pErr == nil {
				absQuran = p
			}
		}
		var absHubParts []string
		for _, part := range strings.Split(*hubConfig, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				if p, pErr := filepath.Abs(trimmed); pErr == nil {
					trimmed = p
				}
				absHubParts = append(absHubParts, trimmed)
			}
		}

		startArgs, err := service.BuildStartArgs(service.StartOptions{
			ConfigPath: absCfg,
			LAN:        *lanMode,
			TLS:        *tlsMode,
			Tunnel:     *tunnelProv,
			Handle:     *handle,
			Host:       *host,
			Port:       *port,
			Profile:    *profile,
			Headless:   *headless,
			Stateful:   *stateful,
			Tray:       *trayMode,
			HubConfig:  strings.Join(absHubParts, ","),
			QuranDB:    absQuran,
		})
		if err != nil {
			return err
		}

		ctx := context.Background()
		pathEnv := service.CaptureLoginPATH(ctx, runtime.GOOS, os.Getenv("SHELL"), os.Getenv("PATH"), nil)
		spec := service.Spec{
			BinaryPath: exePath,
			StartArgs:  startArgs,
			PathEnv:    pathEnv,
		}
		res, err := mgr.Install(ctx, spec, *backend, *dryRun)
		if err != nil {
			return err
		}
		if res.DryRun {
			fmt.Printf("# Dry-run (%s) target: %s\n%s", res.Backend, res.UnitPath, res.Rendered)
			return nil
		}
		fmt.Printf("Installed harmony-mcp user service (%s): %s\n", res.Backend, res.UnitPath)
		if res.Activated {
			if res.Backend == service.BackendWindowsTask || res.Backend == service.BackendWindowsStartup {
				fmt.Println("Status: registered (starts on user logon)")
			} else {
				fmt.Println("Status: enabled and active")
			}
		}
		for _, w := range res.Warnings {
			fmt.Fprintf(os.Stderr, "Warning: %s\n", w)
		}
		return nil

	case "uninstall":
		fs := flag.NewFlagSet("service uninstall", flag.ExitOnError)
		backend := fs.String("backend", service.BackendAuto, "Service backend override: auto, systemd, launchd, schtasks, or startup")
		_ = fs.Parse(args[1:])

		st, err := mgr.Uninstall(context.Background(), service.Spec{}, *backend)
		if err != nil {
			return err
		}
		fmt.Printf("Uninstalled harmony-mcp user service (%s): %s\n", st.Backend, st.UnitPath)
		return nil

	case "status":
		fs := flag.NewFlagSet("service status", flag.ExitOnError)
		backend := fs.String("backend", service.BackendAuto, "Service backend override: auto, systemd, launchd, schtasks, or startup")
		_ = fs.Parse(args[1:])

		st, err := mgr.Status(context.Background(), service.Spec{}, *backend)
		if err != nil {
			return err
		}
		fmt.Printf("Backend  : %s\n", st.Backend)
		fmt.Printf("Installed: %v\n", st.Installed)
		fmt.Printf("Enabled  : %v\n", st.Enabled)
		fmt.Printf("Running  : %v\n", st.Running)
		if st.UnitPath != "" {
			fmt.Printf("Unit Path: %s\n", st.UnitPath)
		}
		if st.Detail != "" {
			fmt.Printf("Detail   : %s\n", st.Detail)
		}
		return nil

	default:
		printServiceUsage()
		return fmt.Errorf("unknown service subcommand %q (expected install, uninstall, or status)", args[0])
	}
}

func cmdRevoke(_ []string) error {
	dir, err := config.DataDir()
	if err != nil {
		return err
	}
	st, err := auth.NewStore(filepath.Join(dir, "oauth_state.dat"))
	if err != nil {
		return err
	}
	if err := st.RevokeAll(); err != nil {
		return err
	}
	fmt.Println("All OAuth tokens and paired clients have been revoked.")
	return nil
}
