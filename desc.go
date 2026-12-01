// Module status in the module list.
//
// Managers show module.prop's description, which is the only place the state is
// visible without opening the control panel. Keep the original wording and put
// a dot plus a short state in front of it.
package main

import (
	"os"
	"regexp"
	"strings"
)

// Where the module lives when config.json predates the module_prop key.
const defaultModuleProp = "/data/adb/modules/localsend_daemon/module.prop"

// The status segment may not contain "· " — that separator has to stay unique
// so the original wording can be recovered from an already-annotated line.
var descPrefixRe = regexp.MustCompile(`^(?:🟢|🟡|🔴) [^·]*· `)

func (a *App) modulePropPath() string {
	if a.cfg.ModuleProp != "" {
		return a.cfg.ModuleProp
	}
	return defaultModuleProp
}

// descriptionStatus is the dot and wording shown in the module list: same
// strings ctl.sh writes, so a stopped daemon and a running one look alike.
func (a *App) descriptionStatus() string {
	a.mu.Lock()
	serving, yielding := a.serving, a.yielding
	a.mu.Unlock()
	switch {
	case yielding:
		return "🟡 让位给官方 App/Standby"
	case serving:
		return "🟢 运行中/Running"
	default:
		return "🟡 启动中/Starting"
	}
}

// updateDescription rewrites the description line, but only when the text
// changes: the manager re-reads this file every time its list refreshes.
func (a *App) updateDescription(status string) {
	path := a.modulePropPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := strings.Split(string(raw), "\n")
	changed := false
	for i, line := range lines {
		if !strings.HasPrefix(line, "description=") {
			continue
		}
		body := descPrefixRe.ReplaceAllString(strings.TrimPrefix(line, "description="), "")
		want := "description=" + status + " · " + body
		if lines[i] != want {
			lines[i] = want
			changed = true
		}
	}
	if !changed {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}
