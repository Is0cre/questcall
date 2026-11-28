package config

import (
	"path/filepath"
	"testing"
)

func TestSaveLoadConfigAndContacts(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	contactsPath := filepath.Join(dir, "contacts.json")

	cfg, exists, err := LoadOrInitConfig(cfgPath)
	if err != nil || exists {
		t.Fatalf("LoadOrInitConfig missing = (%v, %v, %v)", exists, err, cfg.ProfileName)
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

	loaded, exists, err := LoadOrInitConfig(cfgPath)
	if err != nil || !exists {
		t.Fatalf("reload LoadOrInitConfig = (%v, %v)", exists, err)
	}
	if loaded.ProfileName != "Mira" || loaded.WebSetupPort != 8080 || loaded.NetplayPort != 55435 {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}

	contacts := []Contact{
		{Name: "Daddy", ChatID: 101},
		{Name: "Leo", PublicKey: "AABBCCDD00112233445566778899AABBCCDDEEFF00112233445566778899AABB"},
	}
	if err := SaveContacts(contactsPath, contacts); err != nil {
		t.Fatalf("SaveContacts: %v", err)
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
