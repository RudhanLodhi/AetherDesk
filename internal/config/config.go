package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	AppName              = "AetherDesk"
	AppVersion           = "2.1.0"
	DefaultDiscoveryPort = 47890
	DefaultServicePort   = 47891
)

type TrustedDevice struct {
	DeviceID    string    `json:"deviceId"`
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	LastIP      string    `json:"lastIp,omitempty"`
	LastPort    int       `json:"lastPort,omitempty"`
	AddedAt     time.Time `json:"addedAt"`
}

type Settings struct {
	DiscoveryEnabled   bool   `json:"discoveryEnabled"`
	AllowRemoteControl bool   `json:"allowRemoteControl"`
	AllowViewOnly      bool   `json:"allowViewOnly"`
	SyncClipboard      bool   `json:"syncClipboard"`
	SyncClipboardText  bool   `json:"syncClipboardText"`
	SyncClipboardImage bool   `json:"syncClipboardImage"`
	AllowFileTransfer  bool     `json:"allowFileTransfer"`
	FileAccessMode     string   `json:"fileAccessMode"` // "drop_only", "folders", "full"
	SharedFolders      []string `json:"sharedFolders"`
	AllowMicBridge     bool     `json:"allowMicBridge"`
	AllowCameraBridge  bool   `json:"allowCameraBridge"`
	UseDirectUDP       bool   `json:"useDirectUdp"`
	PreferH264         bool   `json:"preferH264"`
	AutoAcceptWithPIN  bool   `json:"autoAcceptWithPin"`
	ReceiveFolder      string `json:"receiveFolder"`
	DefaultQuality     int    `json:"defaultQuality"` // 45..92
	DefaultFPS         int    `json:"defaultFps"`     // 15..60
	Theme              string `json:"theme"`          // "midnight", "ashen", "claude-dark", "claude-light"
}

type Config struct {
	mu sync.RWMutex

	DeviceID       string          `json:"deviceId"`
	DeviceName     string          `json:"deviceName"`
	PIN            string          `json:"pin"`
	ServicePort    int             `json:"servicePort"`
	DiscoveryPort  int             `json:"discoveryPort"`
	Settings       Settings        `json:"settings"`
	TrustedDevices []TrustedDevice `json:"trustedDevices"`

	dataDir     string
	tlsCert     tls.Certificate
	fingerprint string
}

// resolveDataDir stores AetherDesk config, TLS certificates, and UI profile in the OS-standard
// user data directory (LocalAppData on Windows, XDG_DATA_HOME on Linux, Application Support on macOS),
// NEVER cluttering the folder where the user launched AetherDesk!
func resolveDataDir() string {
	var targetDir string
	switch runtime.GOOS {
	case "windows":
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			dir := filepath.Join(localAppData, "AetherDesk")
			if err := os.MkdirAll(dir, 0700); err == nil {
				targetDir = dir
			}
		}
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil {
			dir := filepath.Join(home, "Library", "Application Support", "AetherDesk")
			if err := os.MkdirAll(dir, 0700); err == nil {
				targetDir = dir
			}
		}
	default: // linux & unix
		if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
			dir := filepath.Join(xdg, "aetherdesk")
			if err := os.MkdirAll(dir, 0700); err == nil {
				targetDir = dir
			}
		}
		if targetDir == "" {
			if home, err := os.UserHomeDir(); err == nil {
				dir := filepath.Join(home, ".local", "share", "aetherdesk")
				if err := os.MkdirAll(dir, 0700); err == nil {
					targetDir = dir
				}
			}
		}
	}
	if targetDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir := filepath.Join(home, "Documents", "AetherDesk", ".data")
			if err := os.MkdirAll(dir, 0700); err == nil {
				targetDir = dir
			}
		}
	}
	if targetDir == "" {
		targetDir = filepath.Join(".", "aetherdesk-data")
		_ = os.MkdirAll(targetDir, 0700)
	}

	// Seamless one-time migration from legacy portable aetherdesk-data next to exe (without creating it!)
	if _, err := os.Stat(filepath.Join(targetDir, "config.json")); os.IsNotExist(err) {
		if exe, eErr := os.Executable(); eErr == nil {
			legacyDir := filepath.Join(filepath.Dir(exe), "aetherdesk-data")
			if _, lErr := os.Stat(filepath.Join(legacyDir, "config.json")); lErr == nil {
				for _, name := range []string{"config.json", "cert.pem", "key.pem"} {
					if data, rErr := os.ReadFile(filepath.Join(legacyDir, name)); rErr == nil {
						_ = os.WriteFile(filepath.Join(targetDir, name), data, 0600)
					}
				}
			}
		}
	}
	return targetDir
}

func defaultReceiveFolder() string {
	home, err := os.UserHomeDir()
	if err == nil {
		docs := filepath.Join(home, "Documents", "AetherDesk")
		if err := os.MkdirAll(docs, 0755); err == nil {
			return docs
		}
		dl := filepath.Join(home, "Downloads", "AetherDesk")
		_ = os.MkdirAll(dl, 0755)
		return dl
	}
	dir := filepath.Join(".", "Received")
	_ = os.MkdirAll(dir, 0755)
	return dir
}

func GeneratePIN() string {
	n, err := rand.Int(rand.Reader, big.NewInt(900000))
	if err != nil {
		return fmt.Sprintf("%06d", time.Now().UnixNano()%900000+100000)
	}
	return fmt.Sprintf("%06d", n.Int64()+100000)
}

func generateID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func validTheme(t string) bool {
	switch t {
	case "midnight", "ashen", "claude-dark", "claude-light":
		return true
	}
	return false
}

func Load() (*Config, error) {
	return LoadFromDir(resolveDataDir())
}

func LoadFromDir(dataDir string) (*Config, error) {
	_ = os.MkdirAll(dataDir, 0700)
	cfgPath := filepath.Join(dataDir, "config.json")

	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		switch runtime.GOOS {
		case "linux":
			hostname = "Linux-PC"
		case "darwin":
			hostname = "Mac"
		default:
			hostname = "Windows-PC"
		}
	}

	cfg := &Config{
		DeviceID:      generateID(),
		DeviceName:    hostname,
		PIN:           GeneratePIN(),
		ServicePort:   DefaultServicePort,
		DiscoveryPort: DefaultDiscoveryPort,
		Settings: Settings{
			DiscoveryEnabled:   true,
			AllowRemoteControl: true,
			AllowViewOnly:      true,
			SyncClipboard:      true,
			SyncClipboardText:  true,
			SyncClipboardImage: true,
			AllowFileTransfer:  true,
			FileAccessMode:     "drop_only",
			SharedFolders:      []string{},
			AllowMicBridge:     true,
			AllowCameraBridge:  true,
			UseDirectUDP:       true,
			PreferH264:         true,
			AutoAcceptWithPIN:  false,
			ReceiveFolder:      defaultReceiveFolder(),
			DefaultQuality:     72,
			DefaultFPS:         30,
			Theme:              "midnight",
		},
		TrustedDevices: []TrustedDevice{},
		dataDir:        dataDir,
	}

	if data, err := os.ReadFile(cfgPath); err == nil {
		_ = json.Unmarshal(data, cfg)
		// Migrate older v1.1 configs that didn't have the granular fields yet
		var raw map[string]any
		if json.Unmarshal(data, &raw) == nil {
			if sm, ok := raw["settings"].(map[string]any); ok {
				if _, ok := sm["syncClipboardText"]; !ok {
					cfg.Settings.SyncClipboardText = cfg.Settings.SyncClipboard
				}
				if _, ok := sm["syncClipboardImage"]; !ok {
					cfg.Settings.SyncClipboardImage = cfg.Settings.SyncClipboard
				}
				if _, ok := sm["allowMicBridge"]; !ok {
					cfg.Settings.AllowMicBridge = true
				}
				if _, ok := sm["allowCameraBridge"]; !ok {
					cfg.Settings.AllowCameraBridge = true
				}
				if _, ok := sm["discoveryEnabled"]; !ok {
					cfg.Settings.DiscoveryEnabled = true
				}
				if _, ok := sm["useDirectUdp"]; !ok {
					cfg.Settings.UseDirectUDP = true
				}
				if _, ok := sm["preferH264"]; !ok {
					cfg.Settings.PreferH264 = true
				}
				if _, ok := sm["fileAccessMode"]; !ok {
					cfg.Settings.FileAccessMode = "drop_only"
				}
			}
		}
	}

	switch cfg.Settings.FileAccessMode {
	case "drop_only", "folders", "full":
	default:
		cfg.Settings.FileAccessMode = "drop_only"
	}
	if cfg.Settings.SharedFolders == nil {
		cfg.Settings.SharedFolders = []string{}
	}

	if cfg.DeviceID == "" {
		cfg.DeviceID = generateID()
	}
	if cfg.DeviceName == "" {
		cfg.DeviceName = hostname
	}
	if len(cfg.PIN) != 6 {
		cfg.PIN = GeneratePIN()
	}
	if cfg.ServicePort <= 0 {
		cfg.ServicePort = DefaultServicePort
	}
	if cfg.DiscoveryPort <= 0 {
		cfg.DiscoveryPort = DefaultDiscoveryPort
	}
	if cfg.Settings.ReceiveFolder == "" {
		cfg.Settings.ReceiveFolder = defaultReceiveFolder()
	}
	if cfg.Settings.DefaultQuality < 30 || cfg.Settings.DefaultQuality > 95 {
		cfg.Settings.DefaultQuality = 72
	}
	if cfg.Settings.DefaultFPS < 5 || cfg.Settings.DefaultFPS > 60 {
		cfg.Settings.DefaultFPS = 30
	}
	if !validTheme(cfg.Settings.Theme) {
		cfg.Settings.Theme = "midnight"
	}
	_ = os.MkdirAll(cfg.Settings.ReceiveFolder, 0755)

	if err := cfg.loadOrCreateCert(); err != nil {
		return nil, err
	}
	_ = cfg.Save()
	return cfg, nil
}

func (c *Config) DataDir() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.dataDir
}

func (c *Config) loadOrCreateCert() error {
	certPath := filepath.Join(c.dataDir, "device.crt")
	keyPath := filepath.Join(c.dataDir, "device.key")

	if _, err := os.Stat(certPath); err == nil {
		if _, err := os.Stat(keyPath); err == nil {
			cert, err := tls.LoadX509KeyPair(certPath, keyPath)
			if err == nil && len(cert.Certificate) > 0 {
				c.tlsCert = cert
				c.fingerprint = CertFingerprint(cert.Certificate[0])
				return nil
			}
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate key: %w", err)
	}

	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "AetherDesk-" + c.DeviceID[:8],
			Organization: []string{"AetherDesk Local"},
		},
		NotBefore:             time.Now().Add(-1 * time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		return fmt.Errorf("create cert: %w", err)
	}

	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return fmt.Errorf("marshal key: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes})

	if err := os.WriteFile(certPath, certPEM, 0600); err != nil {
		return err
	}
	if err := os.WriteFile(keyPath, keyPEM, 0600); err != nil {
		return err
	}

	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return err
	}
	c.tlsCert = cert
	c.fingerprint = CertFingerprint(derBytes)
	return nil
}

func CertFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func ShortFingerprint(fp string) string {
	if len(fp) < 16 {
		return fp
	}
	return fmt.Sprintf("%s:%s:%s:%s", fp[0:4], fp[4:8], fp[8:12], fp[12:16])
}

func (c *Config) Save() error {
	c.mu.RLock()
	data, err := json.MarshalIndent(c, "", "  ")
	dir := c.dataDir
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "config.json"), data, 0600)
}

func (c *Config) TLSCert() tls.Certificate {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.tlsCert
}

func (c *Config) Fingerprint() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.fingerprint
}

func (c *Config) GetPIN() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.PIN
}

func (c *Config) RotatePIN() string {
	c.mu.Lock()
	c.PIN = GeneratePIN()
	pin := c.PIN
	c.mu.Unlock()
	_ = c.Save()
	return pin
}

func (c *Config) SetPIN(pin string) {
	pin = strings.TrimSpace(pin)
	if len(pin) != 6 {
		return
	}
	for _, ch := range pin {
		if ch < '0' || ch > '9' {
			return
		}
	}
	c.mu.Lock()
	c.PIN = pin
	c.mu.Unlock()
	_ = c.Save()
}

func (c *Config) GetDeviceName() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.DeviceName
}

func (c *Config) SetDeviceName(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	if len(name) > 48 {
		name = name[:48]
	}
	c.mu.Lock()
	c.DeviceName = name
	c.mu.Unlock()
	_ = c.Save()
}

func (c *Config) GetSettings() Settings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Settings
}

func (c *Config) UpdateSettings(s Settings) {
	c.mu.Lock()
	if s.ReceiveFolder != "" {
		_ = os.MkdirAll(s.ReceiveFolder, 0755)
	} else {
		s.ReceiveFolder = c.Settings.ReceiveFolder
	}
	if s.DefaultQuality < 30 || s.DefaultQuality > 95 {
		s.DefaultQuality = c.Settings.DefaultQuality
	}
	if s.DefaultFPS < 5 || s.DefaultFPS > 60 {
		s.DefaultFPS = c.Settings.DefaultFPS
	}
	if !validTheme(s.Theme) {
		s.Theme = c.Settings.Theme
	}
	s.SyncClipboard = s.SyncClipboardText || s.SyncClipboardImage
	c.Settings = s
	c.mu.Unlock()
	_ = c.Save()
}

func (c *Config) IsTrusted(deviceID, fingerprint string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, td := range c.TrustedDevices {
		if td.DeviceID == deviceID && td.Fingerprint == fingerprint {
			return true
		}
	}
	return false
}

func (c *Config) TrustDevice(deviceID, name, fingerprint string) {
	c.mu.Lock()
	found := false
	for i := range c.TrustedDevices {
		if c.TrustedDevices[i].DeviceID == deviceID {
			c.TrustedDevices[i].Name = name
			c.TrustedDevices[i].Fingerprint = fingerprint
			c.TrustedDevices[i].AddedAt = time.Now()
			found = true
			break
		}
	}
	if !found {
		c.TrustedDevices = append(c.TrustedDevices, TrustedDevice{
			DeviceID:    deviceID,
			Name:        name,
			Fingerprint: fingerprint,
			AddedAt:     time.Now(),
		})
	}
	c.mu.Unlock()
	_ = c.Save()
}

func (c *Config) UpdateTrustedAddr(deviceID, ip string, port int) {
	if deviceID == "" || ip == "" {
		return
	}
	c.mu.Lock()
	changed := false
	for i := range c.TrustedDevices {
		if c.TrustedDevices[i].DeviceID == deviceID {
			if c.TrustedDevices[i].LastIP != ip || (port > 0 && c.TrustedDevices[i].LastPort != port) {
				c.TrustedDevices[i].LastIP = ip
				if port > 0 {
					c.TrustedDevices[i].LastPort = port
				}
				changed = true
			}
			break
		}
	}
	c.mu.Unlock()
	if changed {
		_ = c.Save()
	}
}

func (c *Config) RemoveTrusted(deviceID string) {
	c.mu.Lock()
	out := make([]TrustedDevice, 0, len(c.TrustedDevices))
	for _, td := range c.TrustedDevices {
		if td.DeviceID != deviceID {
			out = append(out, td)
		}
	}
	c.TrustedDevices = out
	c.mu.Unlock()
	_ = c.Save()
}

func (c *Config) ListTrusted() []TrustedDevice {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]TrustedDevice, len(c.TrustedDevices))
	copy(out, c.TrustedDevices)
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}
