package tray

// Callbacks connects the system tray menu actions to the running daemon.
type Callbacks struct {
	IsPaused      func() bool
	TogglePause   func() bool
	OpenDashboard func()
	CopyMCPURL    func()
	CopyPIN       func()
	CopyPairURI   func()
	Quit          func()
}

// Tray controls a desktop notification-area (system tray) icon.
type Tray interface {
	// Refresh syncs the tray icon and tooltip with the current pause state.
	Refresh()
	// Close removes the tray icon and stops its UI thread cleanly.
	Close() error
}

type noopTray struct{}

func (noopTray) Refresh()     {}
func (noopTray) Close() error { return nil }
