package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLoadConfigAndContacts(t *testing.T) {
	dir := t.TempDir()
	secureDir := filepath.Join(dir, "secure")
	cfgPath := filepath.Join(secureDir, "config.json")
	contactsPath := filepath.Join(secureDir, "contacts.json")

	cfg, exists, err := LoadOrInitConfig(cfgPath)
	if err != nil || exists {
		t.Fatalf("LoadOrInitConfig missing = (%v, %v, %v)", exists, err, cfg.ProfileName)
	}
	if cfg.BroadcastLANName {
		t.Fatal("expected BroadcastLANName to default to false")
	}
	if IsConfigured(cfg, nil) {
		t.Fatal("expected unconfigured before token/contacts")
	}

	cfg.ProfileName = "Mira"
	cfg.BotToken = "12345:ABC"
	cfg.YggdrasilPeers = []string{"tls://peer.example:443"}
	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if fi, err := os.Stat(secureDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("secure dir mode = %v (err=%v), want 0700", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(cfgPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config.json mode = %v (err=%v), want 0600", fi.Mode().Perm(), err)
	}

	loaded, exists, err := LoadOrInitConfig(cfgPath)
	if err != nil || !exists {
		t.Fatalf("reload LoadOrInitConfig = (%v, %v)", exists, err)
	}
	if loaded.ProfileName != "Mira" || loaded.WebSetupPort != 8080 || loaded.NetplayPort != 55435 || loaded.BroadcastLANName {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}

	contacts := []Contact{
		{Name: "Daddy", ChatID: 101},
		{Name: "Leo", PublicKey: "AABBCCDD00112233445566778899AABBCCDDEEFF00112233445566778899AABB"},
	}
	if err := SaveContacts(contactsPath, contacts); err != nil {
		t.Fatalf("SaveContacts: %v", err)
	}
	if fi, err := os.Stat(contactsPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("contacts.json mode = %v (err=%v), want 0600", fi.Mode().Perm(), err)
	}
	loadedContacts, err := LoadContacts(contactsPath)
	if err != nil {
		t.Fatalf("LoadContacts: %v", err)
	}
	if len(loadedContacts) != 2 {
		t.Fatalf("loadedContacts len = %d, want 2", len(loadedContacts))
	}
	if loadedContacts[0].QueueKey() != 101 || !loadedContacts[1].IsHandheld() || loadedContacts[1].QueueKey() >= 0 {
		t.Fatalf("unexpected contact helpers: %+v", loadedContacts)
	}
	if !IsConfigured(loaded, loadedContacts) {
		t.Fatal("expected IsConfigured=true")
	}
}
