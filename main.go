// localsend-recv — a minimal, dependency-free LocalSend (v2.2 protocol) receiver.
//
// Designed to run as a root daemon on Android (Magisk / KernelSU module) so the
// device is reachable 24/7 without the Flutter app being alive: the daemon is an
// orphan process owned by init, so Android's freezer / App Standby / Doze never
// touch it.
//
// It implements only what a receiver needs:
//   - multicast announcement (so PCs see the device in their list)
//   - POST /api/localsend/v2/register
//   - GET  /api/localsend/v2/info
//   - POST /api/localsend/v2/prepare-upload   (optional PIN)
//   - POST /api/localsend/v2/upload           (raw body -> file)
//   - POST /api/localsend/v2/cancel
//
// It deliberately speaks plain HTTP. LocalSend peers use the protocol the device
// announces (protocol: "http"), so no TLS / certificates are needed.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// protocolVersion is the LocalSend protocol version we speak (v2.2).
	protocolVersion = "2.2"
	// multicastGroup is the LocalSend discovery group (IPv4).
	multicastGroup = "224.0.0.167"
	// multicastPort is the fixed LocalSend discovery port.
	multicastPort = 53317
)

// Config is loaded from config.json next to the binary.
type Config struct {
	Alias       string `json:"alias"`
	Port        int    `json:"port"`
	DownloadDir string `json:"download_dir"`
	Pin         string `json:"pin"`
	Fingerprint string `json:"fingerprint"`
	DeviceModel string `json:"device_model"`
	DeviceType  string `json:"device_type"`
	// AnnounceSeconds is how often the device announces itself on the network.
	AnnounceSeconds int `json:"announce_seconds"`
}

func defaultConfig() Config {
	return Config{
		Alias:           "Android 常驻",
		Port:            53317,
		DownloadDir:     defaultDownloadDir(),
		Pin:             "",
		DeviceType:      "mobile",
		AnnounceSeconds: 10,
	}
}

// defaultDownloadDir picks a sane target: on Android the FUSE view of internal
// storage is not always writable by a root daemon, /data/media/0 is the same
// directory without the FUSE indirection.
func defaultDownloadDir() string {
	if st, err := os.Stat("/data/media/0"); err == nil && st.IsDir() {
		return "/data/media/0/Download/LocalSend"
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "Downloads", "LocalSend")
	}
	return "downloads"
}

func loadConfig(path string) (Config, error) {
	cfg := defaultConfig()
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return cfg, err
		}
		// First start: create the file so the user can edit it.
		cfg.Fingerprint = randomHex(16)
		if cfg.DeviceModel == "" {
			cfg.DeviceModel = hostModel()
		}
		if err := saveConfig(path, cfg); err != nil {
			return cfg, err
		}
		return cfg, nil
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", path, err)
	}
	if cfg.Fingerprint == "" {
		cfg.Fingerprint = randomHex(16)
		if err := saveConfig(path, cfg); err != nil {
			return cfg, err
		}
	}
	if cfg.DeviceModel == "" {
		cfg.DeviceModel = hostModel()
	}
	if cfg.AnnounceSeconds <= 0 {
		cfg.AnnounceSeconds = 10
	}
	return cfg, nil
}

func saveConfig(path string, cfg Config) error {
	raw, err := json.MarshalIndent(cfg, "", "    ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return os.WriteFile(path, raw, 0o644)
}

func hostModel() string {
	if b, err := os.ReadFile("/proc/device-tree/model"); err == nil {
		if s := strings.TrimRight(string(b), "\x00\n"); s != "" {
			return s
		}
	}
	if name, err := os.Hostname(); err == nil {
		return name
	}
	return "Android"
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return hex.EncodeToString([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))
	}
	return hex.EncodeToString(b)
}

// randomUUID returns a RFC 4122 v4 UUID string.
func randomUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return randomHex(16)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// DeviceInfo is the v2.2 "info"/announcement payload (register request and
// multicast announcement share the shape).
type DeviceInfo struct {
	Alias       string `json:"alias"`
	Version     string `json:"version"`
	DeviceModel string `json:"deviceModel,omitempty"`
	DeviceType  string `json:"deviceType,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Port        int    `json:"port"`
	Protocol    string `json:"protocol"`
	Download    bool   `json:"download"`
}

// RegisterResponse is what peers receive from us; it carries no port/protocol.
type RegisterResponse struct {
	Alias       string `json:"alias"`
	Version     string `json:"version"`
	DeviceModel string `json:"deviceModel,omitempty"`
	DeviceType  string `json:"deviceType,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Download    bool   `json:"download"`
}

// App holds the daemon state.
type App struct {
	cfg   Config
	self  DeviceInfo
	start time.Time

	mu  sync.Mutex
	cur *session // at most one active upload session, like LocalSend
}

func newApp(cfg Config) *App {
	return &App{
		cfg: cfg,
		self: DeviceInfo{
			Alias:       cfg.Alias,
			Version:     protocolVersion,
			DeviceModel: cfg.DeviceModel,
			DeviceType:  cfg.DeviceType,
			Fingerprint: cfg.Fingerprint,
			Port:        cfg.Port,
			Protocol:    "http",
			Download:    false,
		},
		start: time.Now(),
	}
}

func main() {
	log.SetFlags(log.LstdFlags)
	exeDir := "."
	if p, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(p)
	}
	cfgPath := flag.String("config", filepath.Join(exeDir, "config.json"), "path to config.json")
	portOverride := flag.Int("port", 0, "override HTTP port")
	dirOverride := flag.String("dir", "", "override download directory")
	noListen := flag.Bool("no-multicast-listen", false, "do not listen for multicast announcements (announce only)")
	flag.Parse()

	cfg, err := loadConfig(*cfgPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if *portOverride > 0 {
		cfg.Port = *portOverride
	}
	if *dirOverride != "" {
		cfg.DownloadDir = *dirOverride
	}
	if err := os.MkdirAll(cfg.DownloadDir, 0o755); err != nil {
		log.Printf("warning: cannot create download dir %s: %v", cfg.DownloadDir, err)
	}

	app := newApp(cfg)
	log.Printf("localsend-recv: alias=%q model=%q fingerprint=%s port=%d dir=%s",
		app.self.Alias, app.self.DeviceModel, app.self.Fingerprint, cfg.Port, cfg.DownloadDir)

	// HTTP server (the receiver API).
	mux := http.NewServeMux()
	mux.HandleFunc("/api/localsend/v2/register", app.handleRegister)
	mux.HandleFunc("/api/localsend/v2/info", app.handleInfo)
	mux.HandleFunc("/api/localsend/v2/prepare-upload", app.handlePrepareUpload)
	mux.HandleFunc("/api/localsend/v2/upload", app.handleUpload)
	mux.HandleFunc("/api/localsend/v2/cancel", app.handleCancel)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprintf(w, "localsend-recv (%s)\nalias: %s\nuptime: %s\n", protocolVersion, app.self.Alias, time.Since(app.start).Round(time.Second))
			return
		}
		http.NotFound(w, r)
	})

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("HTTP listening on :%d", cfg.Port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http server: %v", err)
		}
	}()

	// Discovery.
	if !*noListen {
		go app.listenMulticast()
	}
	go app.announceLoop()

	select {} // run forever; init/the module supervises the process
}

// announceLoop sends a burst at start-up and then re-announces periodically, so
// a PC that opens its send tab later still sees the device.
func (a *App) announceLoop() {
	for i := 0; i < 3; i++ {
		a.announce()
		time.Sleep(300 * time.Millisecond)
	}
	interval := time.Duration(a.cfg.AnnounceSeconds) * time.Second
	for {
		time.Sleep(interval)
		a.announce()
	}
}

// announce sends the multicast announcement out of every usable IPv4 interface.
func (a *App) announce() {
	payload, err := json.Marshal(a.self)
	if err != nil {
		return
	}
	group := &net.UDPAddr{IP: net.ParseIP(multicastGroup), Port: multicastPort}

	sent := 0
	ifaces, err := net.Interfaces()
	if err != nil {
		log.Printf("announce: interfaces: %v", err)
		return
	}
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() {
				continue
			}
			conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: ip4}, group)
			if err != nil {
				continue
			}
			_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if _, err := conn.Write(payload); err == nil {
				sent++
			}
			_ = conn.Close()
			break // one address per interface is enough
		}
	}
	if sent == 0 {
		log.Printf("announce: no usable interface (payload %d bytes)", len(payload))
	}
}

// listenMulticast hears announcements of other devices and registers with them,
// so a fresh PC shows up in our logs immediately. Best effort: on Android the
// Wi-Fi driver may filter multicast for unprivileged sockets, and on a PC the
// port may already be owned by the LocalSend app.
func (a *App) listenMulticast() {
	group := &net.UDPAddr{IP: net.ParseIP(multicastGroup), Port: multicastPort}
	conn, err := net.ListenMulticastUDP("udp4", nil, group)
	if err != nil {
		log.Printf("multicast receive unavailable (%v) — announce-only mode", err)
		return
	}
	defer conn.Close()
	_ = conn.SetReadBuffer(1 << 20)
	log.Printf("multicast listening on %s:%d", multicastGroup, multicastPort)

	buf := make([]byte, 64*1024)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			log.Printf("multicast read: %v", err)
			time.Sleep(time.Second)
			continue
		}
		var info DeviceInfo
		if err := json.Unmarshal(buf[:n], &info); err != nil {
			continue
		}
		if info.Fingerprint == a.self.Fingerprint || info.Alias == "" {
			continue // our own announcement bouncing back
		}
		if info.Protocol != "http" {
			continue // we cannot talk TLS (no client certificate)
		}
		log.Printf("heard announcement: %q at %s (%s:%d)", info.Alias, src.IP, info.Protocol, info.Port)
		go a.registerWith(src.IP.String(), info.Port)
	}
}

// registerWith answers an announcement with a register request, which is what
// makes this device appear in the peer's list.
func (a *App) registerWith(host string, port int) {
	if port <= 0 {
		port = 53317
	}
	body, err := json.Marshal(a.self)
	if err != nil {
		return
	}
	url := fmt.Sprintf("http://%s:%d/api/localsend/v2/register", host, port)
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Post(url, "application/json", strings.NewReader(string(body)))
	if err != nil {
		log.Printf("register with %s:%d failed: %v", host, port, err)
		return
	}
	defer resp.Body.Close()
	var peer RegisterResponse
	if err := json.NewDecoder(resp.Body).Decode(&peer); err == nil && peer.Alias != "" {
		log.Printf("registered with %q at %s:%d (http %d)", peer.Alias, host, port, resp.StatusCode)
	}
}
