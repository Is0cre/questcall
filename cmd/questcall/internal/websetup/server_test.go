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
	pub       string
	ipv6      string
	pin       string
	name      string
	avatar    string
	nearby    []mesh.NearbyPeer
	addedURIs []string
	pinged    []string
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

	// 2. Profile update
	postJSON(t, appHTTP.URL+"/api/profile", `{"profile_name":"Mira","profile_avatar":"preset:dragon"}`, 200)
	if myMesh.name != "Mira" || myMesh.avatar != "preset:dragon" {
		t.Fatalf("mesh profile not updated: %+v", myMesh)
	}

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
