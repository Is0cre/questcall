package config

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// GroupQueueKey is the reserved inbox/outbox key for the local Group Voice Channel.
// QueueKey() only produces values in [-math.MaxInt64, -1] for mesh peers, so math.MinInt64 cannot collide.
const GroupQueueKey int64 = math.MinInt64

// Config holds runtime configuration for QuestCall.
type Config struct {
	ProfileName         string   `json:"profile_name,omitempty"`
	ProfileAvatar       string   `json:"profile_avatar,omitempty"`
	BotToken            string   `json:"bot_token"`
	DataDir             string   `json:"data_dir"`
	BgDir               string   `json:"bg_dir"`
	BgFile              string   `json:"bg_file,omitempty"`
	DeviceKeyPath       string   `json:"device_key_path,omitempty"`
	YggdrasilPeers      []string `json:"yggdrasil_peers,omitempty"`
	EnableMulticast     bool     `json:"enable_multicast"`
	BroadcastLANName    bool     `json:"broadcast_lan_name"`
	GroupChatEnabled    bool     `json:"group_chat_enabled"`
	GroupMembers        []string `json:"group_members,omitempty"`
	WebSetupPort        int      `json:"web_setup_port,omitempty"`
	NetplayPort         int      `json:"netplay_port,omitempty"`
	RetroArchCmd        string   `json:"retroarch_cmd,omitempty"`
	AudioCaptureDevice  string   `json:"audio_capture_device"`
	AudioPlaybackDevice string   `json:"audio_playback_device"`
	RecordMaxSeconds    int      `json:"record_max_seconds"`
	RecordMinMs         int      `json:"record_min_ms"`
	Rotate              string   `json:"rotate"`
	SwapAB              bool     `json:"swap_ab"`
	PollTimeoutSeconds  int      `json:"poll_timeout_seconds"`
	WiFiInterface       string   `json:"wifi_interface"`
}

// Contact defines an allowed family member (Telegram) or paired friend (Yggdrasil mesh).
type Contact struct {
	ID         string `json:"id,omitempty"`
	Name       string `json:"name"`
	ChatID     int64  `json:"chat_id,omitempty"`
	PublicKey  string `json:"public_key,omitempty"`
	YggIPv6    string `json:"ygg_ipv6,omitempty"`
	PeerURI    string `json:"peer_uri,omitempty"`
	AvatarPath string `json:"avatar_path,omitempty"`
}

// DefaultYggdrasilPeers returns sane community TLS peers for NAT/CGNAT mesh traversal.
func DefaultYggdrasilPeers() []string {
	return []string{
		"tls://51.15.204.214:54321",
		"tls://ygg-uplink.thingylabs.io:443",
	}
}

// QueueKey returns a stable non-zero inbox/outbox key for either Telegram or mesh contacts.
func (c Contact) QueueKey() int64 {
	if c.ChatID != 0 {
		return c.ChatID
	}
	if c.PublicKey == "" {
		return 0
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(c.PublicKey))))
	v := int64(h.Sum64() & 0x7fffffffffffffff)
	if v == 0 {
		v = 1
	}
	return -v
}

// IsHandheld reports whether this contact represents a paired QuestCall handheld.
func (c Contact) IsHandheld() bool {
	return strings.TrimSpace(c.PublicKey) != ""
}

// DefaultConfig returns sensible defaults for ROCKNIX / PortMaster aarch64 handhelds.
func DefaultConfig() Config {
	return Config{
		ProfileName:        "Player",
		ProfileAvatar:      "preset:fox",
		DataDir:            "/storage/.config/questcall/data",
		BgDir:              "/storage/.config/questcall/bg",
		DeviceKeyPath:      "/storage/.config/questcall/data/device_key.json",
		YggdrasilPeers:     DefaultYggdrasilPeers(),
		EnableMulticast:    true,
		WebSetupPort:       8080,
		NetplayPort:        55435,
		RecordMaxSeconds:   60,
		RecordMinMs:        400,
		Rotate:             "auto",
		PollTimeoutSeconds: 25,
		WiFiInterface:      "wlan0",
	}
}

// ApplyDefaults fills omitted numeric/string fields with defaults.
func (c *Config) ApplyDefaults() {
	def := DefaultConfig()
	if c.ProfileName == "" {
		c.ProfileName = def.ProfileName
	}
	if c.ProfileAvatar == "" {
		c.ProfileAvatar = def.ProfileAvatar
	}
	if c.DataDir == "" {
		c.DataDir = def.DataDir
	}
	if c.BgDir == "" {
		c.BgDir = def.BgDir
	}
	if c.DeviceKeyPath == "" {
		c.DeviceKeyPath = filepath.Join(c.DataDir, "device_key.json")
	}
	if c.WebSetupPort <= 0 {
		c.WebSetupPort = def.WebSetupPort
	}
	if c.NetplayPort <= 0 {
		c.NetplayPort = def.NetplayPort
	}
	if c.RecordMaxSeconds <= 0 {
		c.RecordMaxSeconds = def.RecordMaxSeconds
	}
	if c.RecordMinMs <= 0 {
		c.RecordMinMs = def.RecordMinMs
	}
	if c.Rotate == "" {
		c.Rotate = def.Rotate
	}
	if c.PollTimeoutSeconds <= 0 {
		c.PollTimeoutSeconds = def.PollTimeoutSeconds
	}
	if c.WiFiInterface == "" {
		c.WiFiInterface = def.WiFiInterface
	}
	c.GroupMembers = NormalizeGroupMembers(c.GroupMembers)
}

// NormalizeGroupMembers trims, lowercases, and deduplicates peer public keys while preserving order.
func NormalizeGroupMembers(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(keys))
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		norm := strings.ToLower(strings.TrimSpace(k))
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// AuthorizedGroupContacts returns paired handheld contacts listed in GroupMembers when GroupChatEnabled is true.
func (c Config) AuthorizedGroupContacts(contacts []Contact) []Contact {
	if !c.GroupChatEnabled || len(c.GroupMembers) == 0 {
		return nil
	}
	allowed := make(map[string]struct{}, len(c.GroupMembers))
	for _, k := range NormalizeGroupMembers(c.GroupMembers) {
		allowed[k] = struct{}{}
	}
	var members []Contact
	for _, ct := range contacts {
		pk := strings.ToLower(strings.TrimSpace(ct.PublicKey))
		if pk == "" {
			continue
		}
		if _, ok := allowed[pk]; ok {
			ct.PublicKey = pk
			members = append(members, ct)
		}
	}
	return members
}

// LoadConfig reads and validates config JSON from path.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read config %q: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config %q: %w", path, err)
	}
	cfg.ApplyDefaults()
	return cfg, nil
}

// LoadOrInitConfig loads config from path or returns defaults if path does not exist.
func LoadOrInitConfig(path string) (Config, bool, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return cfg, false, nil
	}
	if err != nil {
		return cfg, false, fmt.Errorf("read config %q: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, true, fmt.Errorf("parse config %q: %w", path, err)
	}
	cfg.ApplyDefaults()
	return cfg, true, nil
}

// SaveConfig persists cfg atomically as pretty JSON.
func SaveConfig(path string, cfg Config) error {
	cfg.ApplyDefaults()
	return writeJSONAtomic(path, cfg, 0o600)
}

// LoadContacts reads the family/friend contact list from path.
func LoadContacts(path string) ([]Contact, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read contacts %q: %w", path, err)
	}
	var contacts []Contact
	if err := json.Unmarshal(data, &contacts); err != nil {
		return nil, fmt.Errorf("parse contacts %q: %w", path, err)
	}
	valid := contacts[:0]
	for _, c := range contacts {
		if strings.TrimSpace(c.Name) != "" && (c.ChatID != 0 || c.IsHandheld()) {
			c.PublicKey = strings.ToLower(strings.TrimSpace(c.PublicKey))
			valid = append(valid, c)
		}
	}
	if len(valid) == 0 {
		return nil, fmt.Errorf("no valid contacts in %q", path)
	}
	return valid, nil
}

// LoadContactsOptional loads contacts if present, returning an empty slice on missing/empty files.
func LoadContactsOptional(path string) ([]Contact, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read contacts %q: %w", path, err)
	}
	var contacts []Contact
	if err := json.Unmarshal(data, &contacts); err != nil {
		return nil, fmt.Errorf("parse contacts %q: %w", path, err)
	}
	valid := contacts[:0]
	for _, c := range contacts {
		if strings.TrimSpace(c.Name) != "" && (c.ChatID != 0 || c.IsHandheld()) {
			c.PublicKey = strings.ToLower(strings.TrimSpace(c.PublicKey))
			valid = append(valid, c)
		}
	}
	return valid, nil
}

// SaveContacts persists contacts atomically to path.
func SaveContacts(path string, contacts []Contact) error {
	if contacts == nil {
		contacts = []Contact{}
	}
	return writeJSONAtomic(path, contacts, 0o600)
}

// IsConfigured reports whether the device has at least one usable contact or configured Telegram bot.
func IsConfigured(cfg Config, contacts []Contact) bool {
	if len(contacts) > 0 {
		return true
	}
	tok := strings.TrimSpace(cfg.BotToken)
	return tok != "" && tok != "REPLACE_WITH_YOUR_TELEGRAM_BOT_TOKEN"
}

// MockContacts returns sample Telegram and handheld contacts for offline UI testing and previews.
func MockContacts() []Contact {
	return []Contact{
		{Name: "Daddy", ChatID: 100001, AvatarPath: "preset:knight"},
		{Name: "Mom", ChatID: 100002, AvatarPath: "preset:fox"},
		{Name: "Alex", PublicKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", AvatarPath: "preset:astronaut"},
		{Name: "Grandma", ChatID: 100003, AvatarPath: "preset:cat"},
	}
}

func writeJSONAtomic(path string, v any, mode os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
