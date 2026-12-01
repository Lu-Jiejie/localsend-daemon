package main

import (
	"runtime"
	"sync"
	"testing"
)

// The app stores its "save to folder" setting as a path an app can see. Root
// cannot write through the FUSE view, so the daemon rewrites it to /data/media.
func TestReceiveDirMapping(t *testing.T) {
	cases := []struct {
		dest string
		want string
	}{
		{"", ""},
		{"/storage/emulated/0/Download/LocalSend", "/data/media/0/Download/LocalSend"},
		{"/storage/emulated/10/Pictures/in", "/data/media/10/Pictures/in"},
		{"/sdcard/Download/x", "/data/media/0/Download/x"},
		{"/storage/self/primary/DCIM/y", "/data/media/0/DCIM/y"},
		{"/storage/emulated/0/Download/", "/data/media/0/Download"},
		// The app stores a SAF tree URI when the folder was picked in the system
		// picker; root cannot mkdir "content:/", so it has to be resolved.
		{"content://com.android.externalstorage.documents/tree/primary:Download/LocalSend", "/data/media/0/Download/LocalSend"},
		{"content://com.android.externalstorage.documents/tree/primary%3ADownload%2FLocalSend", "/data/media/0/Download/LocalSend"},
		{"content://com.android.externalstorage.documents/tree/1A2B-3C4D:Pictures/in", "/data/media/1A2B-3C4D/Pictures/in"},
		{"content://com.android.externalstorage.documents/tree/primary:Download/document/primary:Download", "/data/media/0/Download"},
		{"content://com.android.providers.downloads.documents/tree/raw:Download", ""},
	}
	for _, c := range cases {
		s := &appSettings{Destination: c.dest}
		if got := s.receiveDir(); got != c.want {
			t.Errorf("receiveDir(%q) = %q, want %q", c.dest, got, c.want)
		}
	}
}

// Sender policy: the app's own quick-save mode decides who may upload.
func TestSenderPolicy(t *testing.T) {
	base := senderPolicy{quickSave: "paired", favorites: map[string]bool{"AA": true}, pin: "1234"}

	if code, _ := base.check("192.168.0.5", "AA", "1234"); code != 0 {
		t.Errorf("favorite + pin should pass, got %d", code)
	}
	if code, _ := base.check("192.168.0.5", "AA", ""); code != 401 {
		t.Errorf("missing pin should be 401, got %d", code)
	}
	if code, _ := base.check("192.168.0.5", "BB", "1234"); code != 403 {
		t.Errorf("stranger in paired mode should be 403, got %d", code)
	}

	blocked := base
	blocked.blacklist = []string{"192.168.0.0/24"}
	if code, _ := blocked.check("192.168.0.5", "AA", "1234"); code != 403 {
		t.Errorf("blacklist should win, got %d", code)
	}

	open := senderPolicy{quickSave: "on"}
	if code, _ := open.check("10.0.0.1", "ZZ", ""); code != 0 {
		t.Errorf("quick save on should accept anyone, got %d", code)
	}

	off := senderPolicy{quickSave: "off"}
	if code, _ := off.check("10.0.0.1", "ZZ", ""); code != 403 {
		t.Errorf("quick save off without pin should be 403, got %d", code)
	}
	off.pin = "1234"
	if code, _ := off.check("10.0.0.1", "ZZ", "1234"); code != 0 {
		t.Errorf("quick save off with a matching pin should pass, got %d", code)
	}
}

// The yield loop asks the watcher every tick; it must find a live process and
// must not touch /proc on a host without one.
func TestProcWatch(t *testing.T) {
	if runtime.GOOS != "linux" {
		if got := newProcWatch("whatever").pid(); got != "" {
			t.Errorf("without /proc a watch should report nothing, got %q", got)
		}
		return
	}

	w := newProcWatch("localsend-daemon") // this test binary's own path
	pid := w.pid()
	if pid == "" {
		t.Fatal("expected to find the test process itself")
	}
	if again := w.pid(); again != pid {
		t.Errorf("memoised pid changed: %q -> %q", pid, again)
	}
	if got := newProcWatch("no-such-package-xyzq").pid(); got != "" {
		t.Errorf("expected no match, got %q", got)
	}
}

// The yield loop and the runtime snapshot ask from different goroutines; both
// used to write the memo map and crashed the daemon with "concurrent map read
// and map write". Run with -race to keep it that way.
func TestProcWatchConcurrent(t *testing.T) {
	w := newProcWatch("localsend-daemon")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				w.running()
			}
		}()
	}
	wg.Wait()
}
