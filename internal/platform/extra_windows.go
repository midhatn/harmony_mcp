//go:build windows

package platform

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	powrprof             = windows.NewLazySystemDLL("powrprof.dll")
	procSHFileOperationW = shell32.NewProc("SHFileOperationW")
	procLockWorkStation  = user32.NewProc("LockWorkStation")
	procSetSuspendState  = powrprof.NewProc("SetSuspendState")
)

const (
	foDelete          = 0x0003
	fofSilent         = 0x0004
	fofNoConfirmation = 0x0010
	fofAllowUndo      = 0x0040
	fofNoErrorUI      = 0x0400
)

type shFileOpStructW struct {
	Hwnd                 uintptr
	Func                 uint32
	_                    uint32
	From                 *uint16
	To                   *uint16
	Flags                uint16
	_                    uint16
	AnyOperationsAborted int32
	NameMappings         uintptr
	ProgressTitle        *uint16
}

// uiaWorker keeps a single warm PowerShell + UIAutomationClient process alive so
// InspectUI avoids the ~1.2s CLR cold-start and uses CacheRequest + FindAll for ~50ms queries.
type uiaWorker struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
}

var globalUIA = &uiaWorker{}

const uiaWorkerScript = `
$ErrorActionPreference = 'SilentlyContinue'
[Console]::InputEncoding  = [System.Text.UTF8Encoding]::new($false)
[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)
Add-Type -AssemblyName UIAutomationClient
Add-Type -AssemblyName UIAutomationTypes

$cr = New-Object System.Windows.Automation.CacheRequest
$cr.TreeScope = [System.Windows.Automation.TreeScope]::Element
$cr.Add([System.Windows.Automation.AutomationElement]::NameProperty)
$cr.Add([System.Windows.Automation.AutomationElement]::AutomationIdProperty)
$cr.Add([System.Windows.Automation.AutomationElement]::ControlTypeProperty)
$cr.Add([System.Windows.Automation.AutomationElement]::BoundingRectangleProperty)
$cr.Add([System.Windows.Automation.AutomationElement]::IsEnabledProperty)
$cr.Add([System.Windows.Automation.AutomationElement]::IsOffscreenProperty)
$cr.Add([System.Windows.Automation.AutomationElement]::ProcessIdProperty)

$notOffscreen = New-Object System.Windows.Automation.PropertyCondition(
  [System.Windows.Automation.AutomationElement]::IsOffscreenProperty, $false
)

$interactiveTypes = @(
  [System.Windows.Automation.ControlType]::Button,
  [System.Windows.Automation.ControlType]::Edit,
  [System.Windows.Automation.ControlType]::ComboBox,
  [System.Windows.Automation.ControlType]::CheckBox,
  [System.Windows.Automation.ControlType]::RadioButton,
  [System.Windows.Automation.ControlType]::MenuItem,
  [System.Windows.Automation.ControlType]::TabItem,
  [System.Windows.Automation.ControlType]::Hyperlink,
  [System.Windows.Automation.ControlType]::ListItem,
  [System.Windows.Automation.ControlType]::TreeItem,
  [System.Windows.Automation.ControlType]::Slider,
  [System.Windows.Automation.ControlType]::SplitButton,
  [System.Windows.Automation.ControlType]::DataItem,
  [System.Windows.Automation.ControlType]::Document
)
$typeConds = @()
foreach ($ct in $interactiveTypes) {
  $typeConds += New-Object System.Windows.Automation.PropertyCondition(
    [System.Windows.Automation.AutomationElement]::ControlTypeProperty, $ct
  )
}
$interactiveOnlyCond = New-Object System.Windows.Automation.AndCondition(
  $notOffscreen,
  (New-Object System.Windows.Automation.OrCondition($typeConds))
)

[Console]::Out.WriteLine("READY")
[Console]::Out.Flush()

while ($null -ne ($line = [Console]::In.ReadLine())) {
  $parts = $line.Split('|', 7)
  if ($parts.Length -lt 4) {
    [Console]::Out.WriteLine("[]")
    [Console]::Out.Flush()
    continue
  }
  $hwndVal = [Int64]$parts[0]
  $maxElems = [int]$parts[1]
  $interactiveFlag = ($parts[2] -eq '1')
  $scanBudget = [int]$parts[3]
  if ($scanBudget -le 0) { $scanBudget = 2500 }
  $excludedPids = New-Object 'System.Collections.Generic.HashSet[int]'
  if ($parts.Length -ge 5 -and $parts[4] -ne "") {
    foreach ($pidStr in $parts[4].Split(',')) {
      $parsedPid = 0
      if ([int]::TryParse($pidStr, [ref]$parsedPid) -and $parsedPid -gt 0) {
        [void]$excludedPids.Add($parsedPid)
      }
    }
  }
  $excludedNames = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
  if ($parts.Length -ge 6 -and $parts[5] -ne "") {
    foreach ($exName in $parts[5].Split(',')) {
      $trimmed = $exName.Trim()
      if ($trimmed -ne "") {
        [void]$excludedNames.Add($trimmed)
      }
    }
  }
  $queryLower = ""
  if ($parts.Length -ge 7) { $queryLower = $parts[6].Trim().ToLowerInvariant() }
  $hasExcludes = ($excludedPids.Count -gt 0 -or $excludedNames.Count -gt 0)
  $pidDecisionCache = @{}
  try {
    $root = [System.Windows.Automation.AutomationElement]::FromHandle([IntPtr]::new($hwndVal))
    if ($null -eq $root) {
      [Console]::Out.WriteLine("[]")
      [Console]::Out.Flush()
      continue
    }
    $cond = if ($interactiveFlag) { $interactiveOnlyCond } else { $notOffscreen }
    $scope = $cr.Activate()
    try {
      $found = $root.FindAll([System.Windows.Automation.TreeScope]::Descendants, $cond)
    } finally {
      $scope.Dispose()
    }
    $results = New-Object System.Collections.ArrayList
    $count = [math]::Min($found.Count, $scanBudget)
    for ($i = 0; $i -lt $count -and $results.Count -lt $maxElems; $i++) {
      $el = $found.Item($i)
      if ($hasExcludes) {
        $elPid = [int]$el.Cached.ProcessId
        if ($elPid -gt 0) {
          $skipEl = $false
          if ($pidDecisionCache.ContainsKey($elPid)) {
            $skipEl = $pidDecisionCache[$elPid]
          } else {
            if ($excludedPids.Contains($elPid)) {
              $skipEl = $true
            } elseif ($excludedNames.Count -gt 0) {
              try {
                $pName = [System.Diagnostics.Process]::GetProcessById($elPid).ProcessName
                if ($pName -and $excludedNames.Contains($pName)) {
                  $skipEl = $true
                }
              } catch {}
            }
            $pidDecisionCache[$elPid] = $skipEl
          }
          if ($skipEl) {
            continue
          }
        }
      }
      $rect = $el.Cached.BoundingRectangle
      if ([double]::IsInfinity($rect.Width) -or [double]::IsInfinity($rect.Height) -or $rect.Width -le 1 -or $rect.Height -le 1) {
        continue
      }
      $name = ([string]$el.Cached.Name) -replace '[\x00-\x1F]', ' '
      $aid = ([string]$el.Cached.AutomationId) -replace '[\x00-\x1F]', ' '
      $ctype = ($el.Cached.ControlType.ProgrammaticName -replace '^ControlType\.', '') -replace '[\x00-\x1F]', ''
      if ($queryLower -ne "") {
        $qNorm = ($queryLower -replace '[\u2018\u2019]', "'" -replace '[\u201C\u201D]', '"' -replace '\s+', ' ').Trim()
        $nLow = ($name.ToLowerInvariant() -replace '[\u2018\u2019]', "'" -replace '[\u201C\u201D]', '"' -replace '\s+', ' ').Trim()
        $aLow = ($aid.ToLowerInvariant() -replace '[\u2018\u2019]', "'" -replace '[\u201C\u201D]', '"' -replace '\s+', ' ').Trim()
        if (-not $nLow.Contains($qNorm) -and -not $aLow.Contains($qNorm)) {
          continue
        }
      } elseif (-not $interactiveFlag -and -not $name -and -not $aid) {
        continue
      }
      $x = [int][math]::Round($rect.X)
      $y = [int][math]::Round($rect.Y)
      $w = [int][math]::Round($rect.Width)
      $h = [int][math]::Round($rect.Height)
      [void]$results.Add([pscustomobject]@{
        name = $name
        control_type = $ctype
        automation_id = $aid
        x = $x
        y = $y
        width = $w
        height = $h
        center_x = [int]($x + $w / 2)
        center_y = [int]($y + $h / 2)
        enabled = [bool]$el.Cached.IsEnabled
      })
    }
    if ($results.Count -eq 0) {
      [Console]::Out.WriteLine("[]")
    } elseif ($results.Count -eq 1) {
      [Console]::Out.WriteLine("[" + ($results[0] | ConvertTo-Json -Compress -Depth 3) + "]")
    } else {
      [Console]::Out.WriteLine(($results | ConvertTo-Json -Compress -Depth 3))
    }
  } catch {
    [Console]::Out.WriteLine("[]")
  }
  [Console]::Out.Flush()
}
`

func (w *uiaWorker) ensureStartedLocked() error {
	if w.cmd != nil && w.cmd.Process != nil && w.cmd.ProcessState == nil {
		return nil
	}
	w.resetLocked()

	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", uiaWorkerScript)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start UIA worker: %w", err)
	}

	reader := bufio.NewReaderSize(stdoutPipe, 256*1024)
	readyCh := make(chan error, 1)
	go func() {
		line, err := reader.ReadString('\n')
		if err != nil {
			readyCh <- err
			return
		}
		if strings.TrimSpace(line) != "READY" {
			readyCh <- fmt.Errorf("unexpected UIA worker banner: %q", strings.TrimSpace(line))
			return
		}
		readyCh <- nil
	}()

	select {
	case err := <-readyCh:
		if err != nil {
			_ = stdin.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return err
		}
	case <-time.After(10 * time.Second):
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return errors.New("timed out starting UIA worker")
	}

	w.cmd = cmd
	w.stdin = stdin
	w.stdout = reader
	return nil
}

func (w *uiaWorker) resetLocked() {
	if w.stdin != nil {
		_ = w.stdin.Close()
		w.stdin = nil
	}
	if w.cmd != nil && w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
		_ = w.cmd.Wait()
	}
	w.cmd = nil
	w.stdout = nil
}

func (w *uiaWorker) query(ctx context.Context, hwnd uint64, maxElements int, interactiveOnly bool, elementBudget int, filterQuery string, excludedPIDs []uint32, excludedNames []string) ([]UIElement, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if err := w.ensureStartedLocked(); err != nil {
		return nil, err
	}

	reqLine := formatUIAQueryLine(hwnd, maxElements, interactiveOnly, elementBudget, excludedPIDs, excludedNames, filterQuery)

	if _, err := io.WriteString(w.stdin, reqLine); err != nil {
		// Retry once on broken pipe.
		w.resetLocked()
		if err := w.ensureStartedLocked(); err != nil {
			return nil, err
		}
		if _, err := io.WriteString(w.stdin, reqLine); err != nil {
			return nil, err
		}
	}

	type readRes struct {
		line string
		err  error
	}
	stdout := w.stdout
	if stdout == nil {
		w.resetLocked()
		return nil, errors.New("UIA worker stdout not initialized")
	}
	resCh := make(chan readRes, 1)
	go func(r *bufio.Reader) {
		line, err := r.ReadString('\n')
		resCh <- readRes{line: line, err: err}
	}(stdout)

	timeout := time.NewTimer(8 * time.Second)
	defer timeout.Stop()

	var raw string
	select {
	case r := <-resCh:
		if r.err != nil {
			w.resetLocked()
			return nil, fmt.Errorf("UIA worker read: %w", r.err)
		}
		raw = strings.TrimSpace(r.line)
	case <-timeout.C:
		w.resetLocked()
		return nil, errors.New("UIA inspect timed out")
	case <-ctx.Done():
		w.resetLocked()
		return nil, ctx.Err()
	}

	if raw == "" || raw == "[]" {
		return []UIElement{}, nil
	}
	cleanRaw := sanitizeJSONControlChars(raw)
	var elems []UIElement
	if err := json.Unmarshal([]byte(cleanRaw), &elems); err != nil {
		return nil, fmt.Errorf("parse UIA JSON: %w", err)
	}
	return elems, nil
}

// sanitizeJSONControlChars strips unescaped ASCII control bytes (< 0x20, except whitespace)
// that accessibility labels occasionally emit into PowerShell's ConvertTo-Json output.
func sanitizeJSONControlChars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func formatUIAQueryLine(hwnd uint64, maxElements int, interactiveOnly bool, elementBudget int, excludedPIDs []uint32, excludedNames []string, filterQuery string) string {
	interFlag := 0
	if interactiveOnly {
		interFlag = 1
	}
	if elementBudget <= 0 {
		elementBudget = 2500
	}

	var pidBuf strings.Builder
	for _, pid := range excludedPIDs {
		if pid == 0 {
			continue
		}
		if pidBuf.Len() > 0 {
			pidBuf.WriteByte(',')
		}
		pidBuf.WriteString(strconv.FormatUint(uint64(pid), 10))
	}

	fieldCleaner := strings.NewReplacer("\r", "", "\n", "", "|", "", ",", "")
	var nameBuf strings.Builder
	for _, name := range excludedNames {
		cleaned := fieldCleaner.Replace(normalizeProcessName(name))
		if cleaned == "" {
			continue
		}
		if nameBuf.Len() > 0 {
			nameBuf.WriteByte(',')
		}
		nameBuf.WriteString(cleaned)
	}

	cleanQuery := strings.NewReplacer("\r", " ", "\n", " ", "|", " ").Replace(strings.TrimSpace(filterQuery))
	return fmt.Sprintf("%d|%d|%d|%d|%s|%s|%s\n", hwnd, maxElements, interFlag, elementBudget, pidBuf.String(), nameBuf.String(), cleanQuery)
}

// findExcludedPIDs snapshots running Windows processes and returns the PIDs
// whose executable names match excludeSet.
func findExcludedPIDs(excludeSet map[string]struct{}) (map[uint32]struct{}, []uint32) {
	if len(excludeSet) == 0 {
		return nil, nil
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, nil
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snap, &entry); err != nil {
		return nil, nil
	}

	pidSet := make(map[uint32]struct{})
	var pids []uint32
	for {
		name := windows.UTF16ToString(entry.ExeFile[:])
		if isProcessExcludedSet(name, excludeSet) {
			if _, seen := pidSet[entry.ProcessID]; !seen {
				pidSet[entry.ProcessID] = struct{}{}
				pids = append(pids, entry.ProcessID)
			}
		}
		if err := windows.Process32Next(snap, &entry); err != nil {
			break
		}
	}
	sort.Slice(pids, func(i, j int) bool { return pids[i] < pids[j] })
	return pidSet, pids
}

func getWindowPID(hwnd uintptr) uint32 {
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

// InspectUI inspects the Windows UI Automation accessibility tree for the foreground or target window
// using a warm persistent UIA worker with native ControlType filtering and CacheRequest + FindAll.
func (b *windowsBackend) InspectUI(ctx context.Context, opts UIInspectOptions) ([]UIElement, string, error) {
	return b.inspectUIWith(
		ctx,
		opts,
		func() uintptr {
			h, _, _ := procGetForegroundWindow.Call()
			return h
		},
		getWindowTitle,
		getWindowPID,
		queryProcessName,
		findExcludedPIDs,
		globalUIA.query,
	)
}

func (b *windowsBackend) inspectUIWith(
	ctx context.Context,
	opts UIInspectOptions,
	getForeground func() uintptr,
	getTitle func(uintptr) string,
	getPID func(uintptr) uint32,
	getProcName func(uint32) string,
	snapshotExcludedPIDs func(map[string]struct{}) (map[uint32]struct{}, []uint32),
	queryUIA func(ctx context.Context, hwnd uint64, maxElements int, interactiveOnly bool, elementBudget int, filterQuery string, excludedPIDs []uint32, excludedNames []string) ([]UIElement, error),
) ([]UIElement, string, error) {
	maxElements := opts.MaxElements
	if maxElements <= 0 {
		maxElements = 150
	}
	if maxElements > 400 {
		maxElements = 400
	}

	hwnd := uintptr(opts.WindowHandle)
	if hwnd == 0 {
		hwnd = getForeground()
	}
	if hwnd == 0 {
		return nil, "", errors.New("no foreground window found")
	}

	excludeSet := buildExcludedProcessSet(opts.ExcludeProcesses)
	var excludedPIDs []uint32
	var excludedNames []string
	if len(excludeSet) > 0 {
		hwndPID := getPID(hwnd)
		if hwndPID != 0 && isProcessExcludedSet(getProcName(hwndPID), excludeSet) {
			return []UIElement{}, "", nil
		}
		pidSet, pids := snapshotExcludedPIDs(excludeSet)
		if hwndPID != 0 {
			if _, excluded := pidSet[hwndPID]; excluded {
				return []UIElement{}, "", nil
			}
		}
		excludedPIDs = pids
		excludedNames = sortedExcludedNames(excludeSet)
	}

	winTitle := getTitle(hwnd)

	elems, err := queryUIA(ctx, uint64(hwnd), maxElements, opts.InteractiveOnly, opts.ElementBudget, opts.Query, excludedPIDs, excludedNames)
	if err != nil {
		return nil, winTitle, err
	}
	return elems, winTitle, nil
}

// notifyToastScript is a compile-time constant PowerShell script that reads notification
// text strictly from environment variables and inserts it via XML DOM CreateTextNode,
// completely eliminating PowerShell command injection and XML injection.
const notifyToastScript = `
[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] | Out-Null
[Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType = WindowsRuntime] | Out-Null
$xml = New-Object Windows.Data.Xml.Dom.XmlDocument
$xml.LoadXml("<toast><visual><binding template='ToastText02'><text id='1'></text><text id='2'></text></binding></visual></toast>")
$nodes = $xml.GetElementsByTagName("text")
if ($nodes.Count -ge 2) {
  [void]$nodes.Item(0).AppendChild($xml.CreateTextNode([string]$env:HARMONY_NOTIFY_TITLE))
  [void]$nodes.Item(1).AppendChild($xml.CreateTextNode([string]$env:HARMONY_NOTIFY_MESSAGE))
}
$toast = [Windows.UI.Notifications.ToastNotification]::new($xml)
$notifier = [Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe')
$notifier.Show($toast)
`

func buildNotifyCommand(ctx context.Context, title, message string) *exec.Cmd {
	if strings.TrimSpace(title) == "" {
		title = "Harmony MCP"
	}
	cleanTitle := strings.ReplaceAll(title, "\x00", "")
	cleanMsg := strings.ReplaceAll(message, "\x00", "")
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", notifyToastScript)
	env := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.EqualFold(k, "HARMONY_NOTIFY_TITLE") || strings.EqualFold(k, "HARMONY_NOTIFY_MESSAGE") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HARMONY_NOTIFY_TITLE="+cleanTitle, "HARMONY_NOTIFY_MESSAGE="+cleanMsg)
	cmd.Env = env
	return cmd
}

// Notify displays a native Windows toast notification with zero script interpolation.
func (b *windowsBackend) Notify(ctx context.Context, title, message string) error {
	execCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := buildNotifyCommand(execCtx, title, message)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("toast notification failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// MediaControl sends native Windows media transport and volume keys via SendInput.
func (b *windowsBackend) MediaControl(_ context.Context, action string, steps int) error {
	if steps <= 0 {
		steps = 1
	}
	if steps > 50 {
		steps = 50
	}
	var keyName string
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "play_pause", "play", "pause":
		keyName = "media_play_pause"
		steps = 1
	case "next":
		keyName = "media_next"
		steps = 1
	case "prev", "previous":
		keyName = "media_prev"
		steps = 1
	case "stop":
		keyName = "media_stop"
		steps = 1
	case "mute":
		keyName = "volume_mute"
		steps = 1
	case "volume_up":
		keyName = "volume_up"
	case "volume_down":
		keyName = "volume_down"
	default:
		return fmt.Errorf("unsupported media_control action %q (use play_pause, next, prev, stop, mute, volume_up, volume_down)", action)
	}
	vk, ext, err := parseVirtualKey(keyName)
	if err != nil {
		return err
	}
	for i := 0; i < steps; i++ {
		if err := sendKeyTap(vk, ext); err != nil {
			return err
		}
		if steps > 1 {
			time.Sleep(25 * time.Millisecond)
		}
	}
	return nil
}

// RecyclePath moves a file or folder safely into the Windows Recycle Bin via SHFileOperationW.
func (b *windowsBackend) RecyclePath(_ context.Context, path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	// SHFileOperationW requires a double-null-terminated UTF-16 string.
	encoded := append(utf16.Encode([]rune(abs)), 0, 0)
	op := shFileOpStructW{
		Func:  foDelete,
		From:  &encoded[0],
		Flags: fofAllowUndo | fofNoConfirmation | fofNoErrorUI | fofSilent,
	}
	r, _, _ := procSHFileOperationW.Call(uintptr(unsafe.Pointer(&op)))
	if r != 0 {
		return fmt.Errorf("SHFileOperationW recycle failed (code %d)", r)
	}
	if op.AnyOperationsAborted != 0 {
		return errors.New("recycle operation was aborted")
	}
	return nil
}

// PowerAction locks the workstation, puts the PC to sleep, or adjusts laptop display brightness.
func (b *windowsBackend) PowerAction(ctx context.Context, action string, brightness int) error {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "lock":
		r, _, err := procLockWorkStation.Call()
		if r == 0 {
			return fmt.Errorf("LockWorkStation failed: %w", err)
		}
		return nil
	case "sleep":
		r, _, err := procSetSuspendState.Call(0, 0, 0)
		if r == 0 {
			return fmt.Errorf("SetSuspendState(sleep) failed: %w", err)
		}
		return nil
	case "brightness":
		if brightness < 0 || brightness > 100 {
			return errors.New("brightness must be between 0 and 100")
		}
		script := fmt.Sprintf(`(Get-WmiObject -Namespace root/WMI -Class WmiMonitorBrightnessMethods).WmiSetBrightness(1, %d)`, brightness)
		execCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		cmd := exec.CommandContext(execCtx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("set brightness failed (supported on laptop internal displays): %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	default:
		return fmt.Errorf("unsupported power action %q (use lock, sleep, or brightness)", action)
	}
}
