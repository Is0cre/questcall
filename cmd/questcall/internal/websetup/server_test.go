package websetup

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Is0cre/questcall/cmd/questcall/internal/config"
	"github.com/Is0cre/questcall/cmd/questcall/internal/mesh"
)

type fakeMesh struct {
	pub          string
	ipv6         string
	pin          string
	name         string
	avatar       string
	broadcastLAN bool
	groupEnabled bool
	groupMembers []string
	nearby       []mesh.NearbyPeer
	addedURIs    []string
	pinged       []string
}

func (f *fakeMesh) PublicKeyHex() string                 { return f.pub }
func (f *fakeMesh) YggIPv6() string                      { return f.ipv6 }
func (f *fakeMesh) PairingPIN() string                   { return f.pin }
func (f *fakeMesh) InviteLink() string                   { return mesh.FormatInviteLink(f.pub, "tcp://127.0.0.1:41000") }
func (f *fakeMesh) ListenURI() string                    { return "tcp://127.0.0.1:41000" }
func (f *fakeMesh) NearbyPeers() []mesh.NearbyPeer       { return f.nearby }
func (f *fakeMesh) AddPeerURI(uri string) error          { f.addedURIs = append(f.addedURIs, uri); return nil }
func (f *fakeMesh) PingPeer(pubHex string) error         { f.pinged = append(f.pinged, pubHex); return nil }
func (f *fakeMesh) PeerPresence(pubHex string) mesh.Presence { return mesh.PresenceLAN }
func (f *fakeMesh) UpdateProfile(name, avatar string)    { f.name, f.avatar = name, avatar }
func (f *fakeMesh) SetBroadcastLANName(enabled bool)     { f.broadcastLAN = enabled }
func (f *fakeMesh) SetGroupConfig(enabled bool, memberKeys []string) {
	f.groupEnabled = enabled
	f.groupMembers = append([]string(nil), memberKeys...)
}

func TestWebSetupWizardEndpoints(t *testing.T) {
	// Mock Telegram API
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/botGOOD_TOKEN/getMe":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":10,"is_bot":true,"first_name":"QuestBot","username":"quest_test_bot"}}`))
		case "/botBAD_TOKEN/getMe":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Unauthorized"}`))
		case "/botGOOD_TOKEN/getUpdates":
			_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":12,"message":{"message_id":3,"from":{"id":987654,"first_name":"Mom","username":"mom_tg"},"chat":{"id":987654,"first_name":"Mom"},"text":"/start"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tgSrv.Close()

	// Friend handheld mock for LAN PIN pairing
	friendID, err := mesh.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	friendMesh := &fakeMesh{pub: friendID.PublicKeyHex, ipv6: friendID.YggIPv6, pin: "4821", name: "Leo", avatar: "preset:robot"}
	friendSrvImpl, err := NewServer(Options{
		Config: config.Config{ProfileName: "Leo", ProfileAvatar: "preset:robot", WebSetupPort: 8080},
		Mesh:   friendMesh,
	})
	if err != nil {
		t.Fatal(err)
	}
	friendHTTP := httptest.NewServer(friendSrvImpl.Handler())
	defer friendHTTP.Close()
	friendHostPort := strings.TrimPrefix(friendHTTP.URL, "http://")
	var friendIP string
	var friendPort int
	if idx := strings.LastIndexByte(friendHostPort, ':'); idx > 0 {
		friendIP = friendHostPort[:idx]
		_, _ = json.Marshal(0)
		for _, ch := range friendHostPort[idx+1:] {
			friendPort = friendPort*10 + int(ch-'0')
		}
	}

	dir := t.TempDir()
	myID, _ := mesh.GenerateIdentity()
	myMesh := &fakeMesh{
		pub:  myID.PublicKeyHex,
		ipv6: myID.YggIPv6,
		pin:  "1234",
		name: "Player",
		nearby: []mesh.NearbyPeer{
			{
				Name:      "Leo",
				PublicKey: friendID.PublicKeyHex,
				YggIPv6:   friendID.YggIPv6,
				LANIP:     friendIP,
				WebPort:   friendPort,
				YggPort:   41000,
			},
		},
	}

	var updatedCount int
	srv, err := NewServer(Options{
		ConfigPath:      filepath.Join(dir, "config.json"),
		ContactsPath:    filepath.Join(dir, "contacts.json"),
		Config:          config.DefaultConfig(),
		Mesh:            myMesh,
		TelegramBaseURL: tgSrv.URL,
		DiscoverTimeout: 2 * time.Second,
		OnUpdated: func(cfg config.Config, contacts []config.Contact) {
			updatedCount++
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	appHTTP := httptest.NewServer(srv.Handler())
	defer appHTTP.Close()

	// 1. Embedded Admin Setup HTML index + /api/status + /api/nearby
	res, err := http.Get(appHTTP.URL + "/")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("GET / failed: %v, status=%v", err, res)
	}
	htmlBuf := new(bytes.Buffer)
	_, _ = htmlBuf.ReadFrom(res.Body)
	res.Body.Close()
	htmlBody := htmlBuf.String()
	for _, want := range []string{"Admin Setup", "Device Profile", "Telegram Link", "shareInviteBtn"} {
		if !strings.Contains(htmlBody, want) {
			t.Fatalf("GET / missing %q", want)
		}
	}
	if strings.Contains(htmlBody, "Parent Setup") {
		t.Fatalf("GET / still contains 'Parent Setup'")
	}

	stRes, err := http.Get(appHTTP.URL + "/api/status")
	if err != nil || stRes.StatusCode != 200 {
		t.Fatalf("GET /api/status failed: %v", err)
	}
	var stPayload struct {
		YggIPv6 string `json:"ygg_ipv6"`
	}
	_ = json.NewDecoder(stRes.Body).Decode(&stPayload)
	stRes.Body.Close()
	if stPayload.YggIPv6 != myID.YggIPv6 {
		t.Fatalf("/api/status ygg_ipv6 = %q, want %q", stPayload.YggIPv6, myID.YggIPv6)
	}

	nbRes, err := http.Get(appHTTP.URL + "/api/nearby")
	if err != nil || nbRes.StatusCode != 200 {
		t.Fatalf("GET /api/nearby failed: %v", err)
	}
	var nbPayload struct {
		Nearby []mesh.NearbyPeer `json:"nearby"`
	}
	_ = json.NewDecoder(nbRes.Body).Decode(&nbPayload)
	nbRes.Body.Close()
	if len(nbPayload.Nearby) != 1 || nbPayload.Nearby[0].WebPort != friendPort {
		t.Fatalf("/api/nearby = %+v, want Leo on web_port=%d", nbPayload.Nearby, friendPort)
	}

	// 2. Profile update (with opt-in BroadcastLANName + activity tracking)
	postJSON(t, appHTTP.URL+"/api/profile", `{"profile_name":"Mira","profile_avatar":"preset:dragon","broadcast_lan_name":true}`, 200)
	if myMesh.name != "Mira" || myMesh.avatar != "preset:dragon" {
		t.Fatalf("mesh profile not updated: %+v", myMesh)
	}
	reloadedCfg, err := config.LoadConfig(filepath.Join(dir, "config.json"))
	if err != nil || !reloadedCfg.BroadcastLANName {
		t.Fatalf("expected broadcast_lan_name=true saved, got %+v (err=%v)", reloadedCfg, err)
	}
	if srv.LastActivity().IsZero() {
		t.Fatal("expected LastActivity to be updated after HTTP requests")
	}

	// Verify Server.Start -> Close -> Start restartability on ephemeral port
	restartSrv, err := NewServer(Options{ListenAddr: "127.0.0.1:0", Config: config.DefaultConfig()})
	if err != nil {
		t.Fatal(err)
	}
	if restartSrv.IsRunning() {
		t.Fatal("expected new server not running before Start")
	}
	if _, err := restartSrv.Start(); err != nil {
		t.Fatalf("Start 1: %v", err)
	}
	if !restartSrv.IsRunning() {
		t.Fatal("expected IsRunning after Start 1")
	}
	if err := restartSrv.Close(); err != nil {
		t.Fatalf("Close 1: %v", err)
	}
	if restartSrv.IsRunning() {
		t.Fatal("expected !IsRunning after Close 1")
	}
	if _, err := restartSrv.Start(); err != nil {
		t.Fatalf("Start 2 after Close: %v", err)
	}
	_ = restartSrv.Close()

	// 3. Test-bot valid + invalid
	postJSON(t, appHTTP.URL+"/api/test-bot", `{"bot_token":"BAD_TOKEN"}`, 502)
	body := postJSON(t, appHTTP.URL+"/api/test-bot", `{"bot_token":"GOOD_TOKEN"}`, 200)
	if !strings.Contains(body, "quest_test_bot") {
		t.Fatalf("unexpected test-bot body: %s", body)
	}

	// 4. Discover /start + Add Parent
	discBody := postJSON(t, appHTTP.URL+"/api/discover-chat", `{"bot_token":"GOOD_TOKEN"}`, 200)
	if !strings.Contains(discBody, "987654") {
		t.Fatalf("unexpected discover-chat body: %s", discBody)
	}
	postJSON(t, appHTTP.URL+"/api/contacts/telegram", `{"name":"Mom","chat_id":987654}`, 200)

	// 5. Wrong PIN fails, valid LAN PIN pairs cleanly
	postJSON(t, appHTTP.URL+"/api/pair", `{"mode":"lan","lan_ip":"`+friendIP+`","web_port":`+itoa(friendPort)+`,"pin":"0000"}`, 502)
	postJSON(t, appHTTP.URL+"/api/pair", `{"mode":"lan","lan_ip":"`+friendIP+`","web_port":`+itoa(friendPort)+`,"pin":"4821","name":"Leo"}`, 200)

	// 6. Remote invite link pairing
	remoteID, _ := mesh.GenerateIdentity()
	remoteLink := mesh.FormatInviteLink(remoteID.PublicKeyHex, "tcp://203.0.113.10:45000")
	postJSON(t, appHTTP.URL+"/api/pair", `{"mode":"link","link":"`+remoteLink+`","name":"Sam"}`, 200)

	contacts, err := config.LoadContacts(filepath.Join(dir, "contacts.json"))
	if err != nil {
		t.Fatalf("LoadContacts: %v", err)
	}
	if len(contacts) != 3 || updatedCount < 4 {
		t.Fatalf("expected 3 saved contacts and >=4 callbacks, got %d contacts, %d updates", len(contacts), updatedCount)
	}

	// 7. GET /api/config returns defaults without leaking bot_token
	cfgGetResp, err := http.Get(appHTTP.URL + "/api/config")
	if err != nil {
		t.Fatalf("GET /api/config: %v", err)
	}
	var cfgBuf bytes.Buffer
	_, _ = cfgBuf.ReadFrom(cfgGetResp.Body)
	cfgGetResp.Body.Close()
	if cfgGetResp.StatusCode != 200 {
		t.Fatalf("GET /api/config status=%d", cfgGetResp.StatusCode)
	}
	if strings.Contains(cfgBuf.String(), "GOOD_TOKEN") || strings.Contains(cfgBuf.String(), `"bot_token"`) {
		t.Fatalf("/api/config leaked bot token: %s", cfgBuf.String())
	}
	var cfgPayload struct {
		GroupChatEnabled bool     `json:"group_chat_enabled"`
		GroupMembers     []string `json:"group_members"`
	}
	if err := json.Unmarshal(cfgBuf.Bytes(), &cfgPayload); err != nil {
		t.Fatal(err)
	}
	if cfgPayload.GroupChatEnabled || len(cfgPayload.GroupMembers) != 0 {
		t.Fatalf("expected default group chat off and empty members, got %+v", cfgPayload)
	}

	// 8. POST /api/config rejects invalid or unpaired keys with HTTP 400
	unpairedID, _ := mesh.GenerateIdentity()
	postJSON(t, appHTTP.URL+"/api/config", `{"group_chat_enabled":true,"group_members":["not-hex"]}`, 400)
	postJSON(t, appHTTP.URL+"/api/config", `{"group_chat_enabled":true,"group_members":["`+unpairedID.PublicKeyHex+`"]}`, 400)

	// 9. POST /api/config succeeds with paired friend keys, updates Mesh, and persists
	postJSON(t, appHTTP.URL+"/api/config", `{"group_chat_enabled":true,"group_members":["`+strings.ToUpper(remoteID.PublicKeyHex)+`","`+friendID.PublicKeyHex+`"]}`, 200)
	if !myMesh.groupEnabled || len(myMesh.groupMembers) != 2 {
		t.Fatalf("expected fakeMesh group updated, got enabled=%v members=%v", myMesh.groupEnabled, myMesh.groupMembers)
	}
	savedCfg, err := config.LoadConfig(filepath.Join(dir, "config.json"))
	if err != nil || !savedCfg.GroupChatEnabled || len(savedCfg.GroupMembers) != 2 {
		t.Fatalf("expected group config persisted, got %+v (err=%v)", savedCfg, err)
	}

	// 10. Deleting a contact prunes its key from group_members
	delReq, _ := http.NewRequest(http.MethodDelete, appHTTP.URL+"/api/contacts", bytes.NewBufferString(`{"public_key":"`+remoteID.PublicKeyHex+`"}`))
	delReq.Header.Set("Content-Type", "application/json")
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE /api/contacts: %v", err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != 200 {
		t.Fatalf("DELETE /api/contacts status=%d", delResp.StatusCode)
	}
	prunedCfg, err := config.LoadConfig(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(prunedCfg.GroupMembers) != 1 || prunedCfg.GroupMembers[0] != friendID.PublicKeyHex {
		t.Fatalf("expected deleted peer pruned from group_members, got %v", prunedCfg.GroupMembers)
	}
}

func postJSON(t *testing.T, url, payload string, wantCode int) string {
	t.Helper()
	resp, err := http.Post(url, "application/json", bytes.NewBufferString(payload))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	if resp.StatusCode != wantCode {
		t.Fatalf("POST %s status = %d, want %d; body=%s", url, resp.StatusCode, wantCode, buf.String())
	}
	return buf.String()
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
