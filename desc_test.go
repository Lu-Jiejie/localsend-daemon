package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const descBody = "Adds the piece LocalSend for Android is missing | 补足 LocalSend 安卓端的后台常驻 | a · b"

func writeProp(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "module.prop")
	content := "id=localsend_daemon\nname=LocalSend Daemon\nversion=v0.0.0\nversionCode=1\ndescription=" + descBody + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func readDesc(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "description=") {
			return strings.TrimPrefix(line, "description=")
		}
	}
	t.Fatal("description line missing")
	return ""
}

func TestUpdateDescription(t *testing.T) {
	path := writeProp(t)
	a := &App{cfg: Config{ModuleProp: path}}

	a.updateDescription("🟢 运行中/Running")
	if got, want := readDesc(t, path), "🟢 运行中/Running · "+descBody; got != want {
		t.Fatalf("annotated text = %q, want %q", got, want)
	}

	// Re-annotating must replace the old dot instead of stacking a second one.
	a.updateDescription("🔴 已停止/Stopped")
	if got, want := readDesc(t, path), "🔴 已停止/Stopped · "+descBody; got != want {
		t.Fatalf("re-annotated text = %q, want %q", got, want)
	}

	// The other lines survive untouched.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "id=localsend_daemon\n") || !strings.HasSuffix(string(raw), "\n") {
		t.Fatalf("module.prop was not preserved: %q", string(raw))
	}
}

func TestUpdateDescriptionMissingFile(t *testing.T) {
	// A build without a module.prop (dev machine, plain binary) must stay quiet.
	a := &App{cfg: Config{ModuleProp: filepath.Join(t.TempDir(), "nope", "module.prop")}}
	a.updateDescription("🟢 运行中/Running")
}

func TestDescriptionStatus(t *testing.T) {
	a := &App{}
	if got := a.descriptionStatus(); !strings.HasPrefix(got, "🟡") {
		t.Fatalf("not serving yet should be 🟡, got %q", got)
	}
	a.serving = true
	if got := a.descriptionStatus(); !strings.HasPrefix(got, "🟢") {
		t.Fatalf("serving should be 🟢, got %q", got)
	}
	a.yielding = true
	if got := a.descriptionStatus(); !strings.HasPrefix(got, "🟡") {
		t.Fatalf("yielding should be 🟡, got %q", got)
	}
}
