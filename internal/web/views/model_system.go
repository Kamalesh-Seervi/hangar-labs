package views

import "time"

// DoctorRow is one host check.
type DoctorRow struct {
	Title, Status, Message, Hint string
}

// DoctorView is the doctor page.
type DoctorView struct {
	// Pending renders the page at once; the checks load next.
	Pending          bool
	Rows             []DoctorRow
	Pass, Warn, Fail int
	Engine           string
	CPUs             int
	Memory           int64
	Ran              time.Time
}

// CertView is the certificates page.
type CertView struct {
	CertPath, Fingerprint, Subject string
	NotAfter                       time.Time
	Permitted, Manual, Notes       []string
	Trusted                        bool
	PEM                            string
}

// ServerView is the server page.
type ServerView struct {
	Mode, Address, Version, Commit, Built, GoVersion, Platform string
	PID                                                        int
	Started                                                    time.Time
	Service                                                    *ServiceView
	ServiceError                                               string
	Logs                                                       []string
	LogsLocation                                               string
	DataDir, ConfigFile, Database                              string
}

// ServiceView is the background service status.
type ServiceView struct {
	Manager, Unit, State       string
	Installed, Loaded, Running bool
	PID                        int
}

// ConfigView is the configuration page.
type ConfigView struct {
	Editor              EditorView
	LogLevel, LogFormat string
	UIAddress           string
	OpenBrowser         bool
	Paths               []KV
	LoadError           string
}

// KV is a labeled value.
type KV struct{ Key, Value string }

// AboutView is the about page.
type AboutView struct {
	Version, Commit, Built, GoVersion, Platform string
	Licenses                                    []KV
}
