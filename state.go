// Runtime state publication.
//
// The module's UI has to be able to describe the daemon while the daemon is
// stopped, so the control path cannot be an HTTP endpoint on the receiver
// (that port is gone the moment you stop it). Instead the daemon publishes a
// small JSON snapshot next to config.json, and ctl.sh merges it with process
// state for the UI.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Writing the snapshot rewrites a file on flash. Five seconds of uptime is not
// worth 17 MB a day, so the snapshot is only rewritten this often unless
// something visible actually changed.
const stateRefreshInterval = 10 * time.Second

// runtimeSnapshot mirrors what the UI shows in its status card.
type runtimeSnapshot struct {
	PID         int    `json:"pid"`
	Version     string `json:"version"`
	Alias       string `json:"alias"`
	Fingerprint string `json:"fingerprint"`
	Port        int    `json:"port"`
	Protocol    string `json:"protocol"`
	DeviceModel string `json:"device_model"`
	DownloadDir string `json:"download_dir"`
	Mirroring   bool   `json:"mirroring"`
	Yielding    bool   `json:"yielding"`
	Serving     bool   `json:"serving"`
	AppRunning  bool   `json:"app_running"`
	UptimeSec   int64  `json:"uptime_seconds"`
	Updated     string `json:"updated"`
	UpdatedSec  int64  `json:"updated_epoch"`
}

// writeRuntime publishes the snapshot atomically (temp file + rename), so the UI
// never reads a half-written file.
func (a *App) writeRuntime() {
	if a.cfg.StateFile == "" {
		return
	}
	a.mu.Lock()
	snap := runtimeSnapshot{
		PID:         os.Getpid(),
		Version:     protocolVersion,
		Alias:       a.self.Alias,
		Fingerprint: a.self.Fingerprint,
		Port:        a.self.Port,
		Protocol:    a.self.Protocol,
		DeviceModel: a.self.DeviceModel,
		DownloadDir: a.dir,
		Mirroring:   a.set != nil,
		Yielding:    a.yielding,
		Serving:     a.serving,
		UptimeSec:   int64(time.Since(a.start).Seconds()),
		Updated:     time.Now().Format(time.RFC3339),
		UpdatedSec:  time.Now().Unix(),
	}
	a.mu.Unlock()
	snap.AppRunning = a.appRunning()

	// The module list is refreshed far more often than the panel is opened, so
	// keep its description line in step with the state as well.
	a.updateDescription(a.descriptionStatus())

	// Skip the write when nothing the UI can see has changed and the file is
	// still recent; uptime alone is not a reason to touch flash every 5s.
	sig := fmt.Sprintf("%s|%d|%t|%t|%t", snap.Alias, snap.Port, snap.Serving, snap.Yielding, snap.AppRunning)
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if sig == a.stateSig && time.Since(a.stateAt) < stateRefreshInterval {
		return
	}

	raw, err := json.MarshalIndent(snap, "", "    ")
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	tmp := a.cfg.StateFile + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, a.cfg.StateFile); err != nil {
		return
	}
	a.stateSig = sig
	a.stateAt = time.Now()
}

// runtimeLoop keeps the snapshot fresh, including the uptime and the "is the
// app running" flag that drives the yielding state.
func (a *App) runtimeLoop() {
	a.writeRuntime()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		a.writeRuntime()
	}
}

// defaultStateFile keeps the snapshot beside config.json, which the module
// already owns (/data/adb/localsend-daemon).
func defaultStateFile(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "runtime.json")
}
