package websetup

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Is0cre/questcall/cmd/questcall/internal/config"
	"github.com/Is0cre/questcall/cmd/questcall/internal/mesh"
	"github.com/Is0cre/questcall/cmd/questcall/internal/relay"
)

//go:embed static/*
var staticFS embed.FS

// MeshController abstracts the embedded Yggdrasil/LAN mesh node for websetup and tests.
type MeshController interface {
	PublicKeyHex() string
	YggIPv6() string
	PairingPIN() string
	InviteLink() string
	ListenURI() string
	NearbyPeers() []mesh.NearbyPeer
	AddPeerURI(uri string) error
	PingPeer(pubHex string) error
	PeerPresence(pubHex string) mesh.Presence
	UpdateProfile(name, avatar string)
	SetBroadcastLANName(enabled bool)
	SetGroupConfig(enabled bool, memberKeys []string)
}

// Options configures the embedded Admin Setup HTTP server.
type Options struct {
	ListenAddr      string
	ConfigPath      string
	ContactsPath    string
	Config          config.Config
	Contacts        []config.Contact
	Mesh            MeshController
	TelegramBaseURL string
	HTTPClient      *http.Client
	DiscoverTimeout time.Duration
	OnUpdated       func(cfg config.Config, contacts []config.Contact)
}

// Server serves the mobile-friendly Admin Setup web interface over HTTP.
type Server struct {
	opts         Options
	mu           sync.Mutex
	cfg          config.Config
	contacts     []config.Contact
	mux          *http.ServeMux
	handler      http.Handler
	httpSrv      *http.Server
	ln           net.Listener
	lastActivity atomic.Int64
}

// NewServer constructs a configured Admin Setup HTTP server.
func NewServer(opts Options) (*Server, error) {
	if opts.ListenAddr == "" {
		port := opts.Config.WebSetupPort
		if port <= 0 {
			port = 8080
		}
		opts.ListenAddr = fmt.Sprintf(":%d", port)
	}
	if opts.DiscoverTimeout <= 0 {
		opts.DiscoverTimeout = 30 * time.Second
	}

	s := &Server{
		opts:     opts,
		cfg:      opts.Config,
		contacts: append([]config.Contact(nil), opts.Contacts...),
		mux:      http.NewServeMux(),
	}

	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	fileSrv := http.FileServer(http.FS(sub))
	s.mux.Handle("/static/", http.StripPrefix("/static/", fileSrv))
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		data, rerr := fs.ReadFile(sub, "index.html")
		if rerr != nil {
			http.Error(w, rerr.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})

	s.mux.HandleFunc("/api/status", s.handleStatus)
	s.mux.HandleFunc("/api/config", s.handleConfig)
	s.mux.HandleFunc("/api/profile", s.handleProfile)
	s.mux.HandleFunc("/api/test-bot", s.handleTestBot)
	s.mux.HandleFunc("/api/discover-chat", s.handleDiscoverChat)
	s.mux.HandleFunc("/api/contacts/telegram", s.handleAddTelegramContact)
	s.mux.HandleFunc("/api/contacts", s.handleDeleteContact)
	s.mux.HandleFunc("/api/nearby", s.handleNearby)
	s.mux.HandleFunc("/api/pair", s.handlePair)
	s.mux.HandleFunc("/api/lan-pair", s.handleLANPair)

	s.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.touchActivity()
		s.mux.ServeHTTP(w, r)
	})

	return s, nil
}

func (s *Server) touchActivity() {
	s.lastActivity.Store(time.Now().UnixNano())
}

// LastActivity returns the timestamp when the setup server was last started or accessed.
func (s *Server) LastActivity() time.Time {
	ns := s.lastActivity.Load()
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// IsRunning reports whether the Admin Setup HTTP listener is currently active.
func (s *Server) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.httpSrv != nil
}

// Handler returns the HTTP handler for httptest and embedded serving.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Start binds the TCP port and starts serving the setup UI asynchronously.
func (s *Server) Start() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.httpSrv != nil && s.ln != nil {
		return s.ln.Addr().String(), nil
	}
	ln, err := net.Listen("tcp", s.opts.ListenAddr)
	if err != nil {
		return "", err
	}
	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	s.ln = ln
	s.httpSrv = srv
	s.touchActivity()
	go func() {
		_ = srv.Serve(ln)
	}()
	return ln.Addr().String(), nil
}

// Close shuts down the HTTP server if started so the port is closed cleanly.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	srv := s.httpSrv
	s.httpSrv = nil
	s.ln = nil
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

func (s *Server) telegramClient(token string) (*relay.Client, error) {
	tok := strings.TrimSpace(token)
	if tok == "" {
		s.mu.Lock()
		tok = strings.TrimSpace(s.cfg.BotToken)
		s.mu.Unlock()
	}
	if tok == "" || tok == "REPLACE_WITH_YOUR_TELEGRAM_BOT_TOKEN" {
		return nil, fmt.Errorf("enter a Telegram Bot Token first")
	}
	cl := relay.NewClient(tok)
	if s.opts.TelegramBaseURL != "" {
		cl.BaseURL = s.opts.TelegramBaseURL
	}
	if s.opts.HTTPClient != nil {
		cl.HTTPClient = s.opts.HTTPClient
	}
	return cl, nil
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.mu.Lock()
	cfg := s.cfg
	contacts := append([]config.Contact(nil), s.contacts...)
	s.mu.Unlock()

	type contactItem struct {
		Name       string `json:"name"`
		ChatID     int64  `json:"chat_id,omitempty"`
		PublicKey  string `json:"public_key,omitempty"`
		YggIPv6    string `json:"ygg_ipv6,omitempty"`
		AvatarPath string `json:"avatar_path,omitempty"`
		Presence   string `json:"presence,omitempty"`
	}
	cview := make([]contactItem, 0, len(contacts))
	for _, c := range contacts {
		pres := ""
		if c.IsHandheld() && s.opts.Mesh != nil {
			pres = string(s.opts.Mesh.PeerPresence(c.PublicKey))
		}
		cview = append(cview, contactItem{
			Name:       c.Name,
			ChatID:     c.ChatID,
			PublicKey:  c.PublicKey,
			YggIPv6:    c.YggIPv6,
			AvatarPath: c.AvatarPath,
			Presence:   pres,
		})
	}

	groupMembers := append([]string(nil), cfg.GroupMembers...)
	if groupMembers == nil {
		groupMembers = []string{}
	}
	resp := map[string]any{
		"profile_name":       cfg.ProfileName,
		"profile_avatar":     cfg.ProfileAvatar,
		"broadcast_lan_name": cfg.BroadcastLANName,
		"group_chat_enabled": cfg.GroupChatEnabled,
		"group_members":      groupMembers,
		"has_bot_token":      strings.TrimSpace(cfg.BotToken) != "" && cfg.BotToken != "REPLACE_WITH_YOUR_TELEGRAM_BOT_TOKEN",
		"setup_url":          fmt.Sprintf("http://%s:%d", mesh.DetectLANIP(), cfg.WebSetupPort),
		"contacts":           cview,
	}
	if s.opts.Mesh != nil {
		resp["public_key"] = s.opts.Mesh.PublicKeyHex()
		resp["ygg_ipv6"] = s.opts.Mesh.YggIPv6()
		resp["pairing_pin"] = s.opts.Mesh.PairingPIN()
		resp["invite_link"] = s.opts.Mesh.InviteLink()
		resp["nearby"] = s.opts.Mesh.NearbyPeers()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		ProfileName      string `json:"profile_name"`
		ProfileAvatar    string `json:"profile_avatar"`
		BroadcastLANName *bool  `json:"broadcast_lan_name,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.ProfileName = strings.TrimSpace(req.ProfileName)
	if req.ProfileName == "" {
		writeErr(w, http.StatusBadRequest, "profile name is required")
		return
	}

	s.mu.Lock()
	s.cfg.ProfileName = req.ProfileName
	if strings.TrimSpace(req.ProfileAvatar) != "" {
		s.cfg.ProfileAvatar = strings.TrimSpace(req.ProfileAvatar)
	}
	if req.BroadcastLANName != nil {
		s.cfg.BroadcastLANName = *req.BroadcastLANName
	}
	cfg := s.cfg
	contacts := append([]config.Contact(nil), s.contacts...)
	s.mu.Unlock()

	if s.opts.Mesh != nil {
		s.opts.Mesh.UpdateProfile(cfg.ProfileName, cfg.ProfileAvatar)
	}
	if err := s.persistLockedCopy(cfg, contacts); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.mu.Lock()
		cfg := s.cfg
		s.mu.Unlock()
		groupMembers := append([]string(nil), cfg.GroupMembers...)
		if groupMembers == nil {
			groupMembers = []string{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"profile_name":       cfg.ProfileName,
			"profile_avatar":     cfg.ProfileAvatar,
			"broadcast_lan_name": cfg.BroadcastLANName,
			"enable_multicast":   cfg.EnableMulticast,
			"group_chat_enabled": cfg.GroupChatEnabled,
			"group_members":      groupMembers,
			"web_setup_port":     cfg.WebSetupPort,
			"netplay_port":       cfg.NetplayPort,
			"has_bot_token":      strings.TrimSpace(cfg.BotToken) != "" && cfg.BotToken != "REPLACE_WITH_YOUR_TELEGRAM_BOT_TOKEN",
		})

	case http.MethodPost:
		var req struct {
			GroupChatEnabled *bool     `json:"group_chat_enabled"`
			GroupMembers     *[]string `json:"group_members"`
			BroadcastLANName *bool     `json:"broadcast_lan_name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}

		s.mu.Lock()
		if req.GroupMembers != nil {
			normalized := config.NormalizeGroupMembers(*req.GroupMembers)
			paired := make(map[string]struct{}, len(s.contacts))
			for _, c := range s.contacts {
				if pk := strings.ToLower(strings.TrimSpace(c.PublicKey)); pk != "" {
					paired[pk] = struct{}{}
				}
			}
			for _, k := range normalized {
				if _, err := mesh.ParsePublicKeyHex(k); err != nil {
					s.mu.Unlock()
					writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid group member key %q", k))
					return
				}
				if _, ok := paired[k]; !ok {
					s.mu.Unlock()
					writeErr(w, http.StatusBadRequest, fmt.Sprintf("group member %q is not in paired contacts", k))
					return
				}
			}
			s.cfg.GroupMembers = normalized
		}
		if req.GroupChatEnabled != nil {
			s.cfg.GroupChatEnabled = *req.GroupChatEnabled
		}
		if req.BroadcastLANName != nil {
			s.cfg.BroadcastLANName = *req.BroadcastLANName
		}
		cfg := s.cfg
		contacts := append([]config.Contact(nil), s.contacts...)
		s.mu.Unlock()

		if s.opts.Mesh != nil {
			s.opts.Mesh.SetBroadcastLANName(cfg.BroadcastLANName)
			s.opts.Mesh.SetGroupConfig(cfg.GroupChatEnabled, cfg.GroupMembers)
		}
		if err := s.persistLockedCopy(cfg, contacts); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		outMembers := append([]string(nil), cfg.GroupMembers...)
		if outMembers == nil {
			outMembers = []string{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                 true,
			"group_chat_enabled": cfg.GroupChatEnabled,
			"group_members":      outMembers,
		})

	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleTestBot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		BotToken string `json:"bot_token"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	cl, err := s.telegramClient(req.BotToken)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	info, err := cl.GetMe(ctx)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if tok := strings.TrimSpace(req.BotToken); tok != "" {
		s.mu.Lock()
		s.cfg.BotToken = tok
		cfg := s.cfg
		contacts := append([]config.Contact(nil), s.contacts...)
		s.mu.Unlock()
		_ = s.persistLockedCopy(cfg, contacts)
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleDiscoverChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		BotToken string `json:"bot_token"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	cl, err := s.telegramClient(req.BotToken)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	timeout := s.opts.DiscoverTimeout
	ctx, cancel := context.WithTimeout(r.Context(), timeout+3*time.Second)
	defer cancel()

	chat, _, err := cl.DiscoverChat(ctx, 0, timeout)
	if err != nil {
		writeErr(w, http.StatusRequestTimeout, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, chat)
}

func (s *Server) handleAddTelegramContact(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Name     string `json:"name"`
		ChatID   int64  `json:"chat_id"`
		BotToken string `json:"bot_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || req.ChatID == 0 {
		writeErr(w, http.StatusBadRequest, "name and chat_id are required")
		return
	}

	s.mu.Lock()
	if tok := strings.TrimSpace(req.BotToken); tok != "" {
		s.cfg.BotToken = tok
	}
	updated := false
	for i := range s.contacts {
		if s.contacts[i].ChatID == req.ChatID {
			s.contacts[i].Name = req.Name
			updated = true
			break
		}
	}
	if !updated {
		s.contacts = append(s.contacts, config.Contact{
			Name:       req.Name,
			ChatID:     req.ChatID,
			AvatarPath: "preset:knight",
		})
	}
	cfg := s.cfg
	contacts := append([]config.Contact(nil), s.contacts...)
	s.mu.Unlock()

	if err := s.persistLockedCopy(cfg, contacts); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "contacts": contacts})
}

func (s *Server) handleDeleteContact(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Name      string `json:"name"`
		ChatID    int64  `json:"chat_id"`
		PublicKey string `json:"public_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	pub := strings.ToLower(strings.TrimSpace(req.PublicKey))

	s.mu.Lock()
	filtered := make([]config.Contact, 0, len(s.contacts))
	removedKeys := make(map[string]struct{})
	for _, c := range s.contacts {
		matchChat := req.ChatID != 0 && c.ChatID == req.ChatID
		matchPeer := pub != "" && strings.ToLower(c.PublicKey) == pub
		matchName := req.ChatID == 0 && pub == "" && c.Name == req.Name
		if matchChat || matchPeer || matchName {
			if pk := strings.ToLower(strings.TrimSpace(c.PublicKey)); pk != "" {
				removedKeys[pk] = struct{}{}
			}
			continue
		}
		filtered = append(filtered, c)
	}
	s.contacts = filtered
	if len(removedKeys) > 0 && len(s.cfg.GroupMembers) > 0 {
		kept := make([]string, 0, len(s.cfg.GroupMembers))
		for _, k := range config.NormalizeGroupMembers(s.cfg.GroupMembers) {
			if _, removed := removedKeys[k]; !removed {
				kept = append(kept, k)
			}
		}
		s.cfg.GroupMembers = kept
	}
	cfg := s.cfg
	contacts := append([]config.Contact(nil), s.contacts...)
	s.mu.Unlock()

	if s.opts.Mesh != nil {
		s.opts.Mesh.SetGroupConfig(cfg.GroupChatEnabled, cfg.GroupMembers)
	}
	if err := s.persistLockedCopy(cfg, contacts); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "contacts": contacts})
}

func (s *Server) handleNearby(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var nearby []mesh.NearbyPeer
	if s.opts.Mesh != nil {
		nearby = s.opts.Mesh.NearbyPeers()
	}
	writeJSON(w, http.StatusOK, map[string]any{"nearby": nearby})
}

func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Mode    string `json:"mode"` // "lan" or "link"
		Link    string `json:"link"`
		Name    string `json:"name"`
		LANIP   string `json:"lan_ip"`
		WebPort int    `json:"web_port"`
		PIN     string `json:"pin"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}

	var contact config.Contact
	switch req.Mode {
	case "lan":
		if strings.TrimSpace(req.LANIP) == "" || len(strings.TrimSpace(req.PIN)) != 4 {
			writeErr(w, http.StatusBadRequest, "lan_ip and 4-digit pin are required")
			return
		}
		port := req.WebPort
		if port <= 0 {
			port = 8080
		}
		remoteResp, err := s.exchangeLANPair(r.Context(), fmt.Sprintf("http://%s:%d/api/lan-pair", req.LANIP, port), strings.TrimSpace(req.PIN))
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			name = remoteResp.Name
		}
		if name == "" {
			name = "Friend"
		}
		contact = config.Contact{
			Name:       name,
			PublicKey:  strings.ToLower(strings.TrimSpace(remoteResp.PublicKey)),
			YggIPv6:    remoteResp.YggIPv6,
			PeerURI:    remoteResp.PeerURI,
			AvatarPath: firstNonEmpty(remoteResp.Avatar, "preset:astronaut"),
		}
	case "link", "":
		pubHex, peerURI, err := mesh.ParseInviteLink(req.Link)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		pubBytes, _ := mesh.ParsePublicKeyHex(pubHex)
		name := strings.TrimSpace(req.Name)
		if name == "" {
			name = "Friend " + strings.ToUpper(pubHex[:4])
		}
		contact = config.Contact{
			Name:       name,
			PublicKey:  pubHex,
			YggIPv6:    mesh.DeriveIPv6(pubBytes),
			PeerURI:    peerURI,
			AvatarPath: "preset:astronaut",
		}
	default:
		writeErr(w, http.StatusBadRequest, "unsupported pair mode")
		return
	}

	if s.opts.Mesh != nil && contact.PublicKey == s.opts.Mesh.PublicKeyHex() {
		writeErr(w, http.StatusBadRequest, "cannot pair device with itself")
		return
	}

	if err := s.upsertHandheldContact(contact); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "contact": contact})
}

type lanPairPayload struct {
	PIN       string `json:"pin"`
	Name      string `json:"name"`
	Avatar    string `json:"avatar,omitempty"`
	PublicKey string `json:"public_key"`
	YggIPv6   string `json:"ygg_ipv6"`
	PeerURI   string `json:"peer_uri,omitempty"`
}

func (s *Server) exchangeLANPair(ctx context.Context, endpoint, pin string) (lanPairPayload, error) {
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()

	out := lanPairPayload{
		PIN:    pin,
		Name:   cfg.ProfileName,
		Avatar: cfg.ProfileAvatar,
	}
	if s.opts.Mesh != nil {
		out.PublicKey = s.opts.Mesh.PublicKeyHex()
		out.YggIPv6 = s.opts.Mesh.YggIPv6()
		if uri := s.opts.Mesh.ListenURI(); uri != "" {
			if _, p, err := net.SplitHostPort(strings.TrimPrefix(uri, "tcp://")); err == nil {
				out.PeerURI = fmt.Sprintf("tcp://%s:%s", mesh.DetectLANIP(), p)
			}
		}
	}
	raw, _ := json.Marshal(out)

	cl := s.opts.HTTPClient
	if cl == nil {
		cl = &http.Client{Timeout: 8 * time.Second}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return lanPairPayload{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := cl.Do(httpReq)
	if err != nil {
		return lanPairPayload{}, fmt.Errorf("reach friend handheld: %w", err)
	}
	defer resp.Body.Close()

	var res struct {
		Error     string `json:"error"`
		Name      string `json:"name"`
		Avatar    string `json:"avatar"`
		PublicKey string `json:"public_key"`
		YggIPv6   string `json:"ygg_ipv6"`
		PeerURI   string `json:"peer_uri"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return lanPairPayload{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if res.Error != "" {
			return lanPairPayload{}, fmt.Errorf("%s", res.Error)
		}
		return lanPairPayload{}, fmt.Errorf("friend handheld returned HTTP %d", resp.StatusCode)
	}
	return lanPairPayload{
		Name:      res.Name,
		Avatar:    res.Avatar,
		PublicKey: res.PublicKey,
		YggIPv6:   res.YggIPv6,
		PeerURI:   res.PeerURI,
	}, nil
}

func (s *Server) handleLANPair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.opts.Mesh == nil {
		writeErr(w, http.StatusServiceUnavailable, "mesh node unavailable")
		return
	}
	var req lanPairPayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	expectedPIN := s.opts.Mesh.PairingPIN()
	if len(req.PIN) != len(expectedPIN) || subtle.ConstantTimeCompare([]byte(req.PIN), []byte(expectedPIN)) != 1 {
		writeErr(w, http.StatusForbidden, "wrong 4-digit pairing PIN")
		return
	}
	if req.PublicKey != "" {
		if _, err := mesh.ParsePublicKeyHex(req.PublicKey); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		contact := config.Contact{
			Name:       firstNonEmpty(strings.TrimSpace(req.Name), "Friend"),
			PublicKey:  strings.ToLower(strings.TrimSpace(req.PublicKey)),
			YggIPv6:    req.YggIPv6,
			PeerURI:    req.PeerURI,
			AvatarPath: firstNonEmpty(req.Avatar, "preset:astronaut"),
		}
		if err := s.upsertHandheldContact(contact); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	peerURI := ""
	if uri := s.opts.Mesh.ListenURI(); uri != "" {
		if _, p, err := net.SplitHostPort(strings.TrimPrefix(uri, "tcp://")); err == nil {
			peerURI = fmt.Sprintf("tcp://%s:%s", mesh.DetectLANIP(), p)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"name":       cfg.ProfileName,
		"avatar":     cfg.ProfileAvatar,
		"public_key": s.opts.Mesh.PublicKeyHex(),
		"ygg_ipv6":   s.opts.Mesh.YggIPv6(),
		"peer_uri":   peerURI,
	})
}

func (s *Server) upsertHandheldContact(contact config.Contact) error {
	s.mu.Lock()
	updated := false
	for i := range s.contacts {
		if strings.EqualFold(s.contacts[i].PublicKey, contact.PublicKey) {
			s.contacts[i] = contact
			updated = true
			break
		}
	}
	if !updated {
		s.contacts = append(s.contacts, contact)
	}
	cfg := s.cfg
	contacts := append([]config.Contact(nil), s.contacts...)
	s.mu.Unlock()

	if s.opts.Mesh != nil {
		if contact.PeerURI != "" {
			_ = s.opts.Mesh.AddPeerURI(contact.PeerURI)
		}
		_ = s.opts.Mesh.PingPeer(contact.PublicKey)
	}
	return s.persistLockedCopy(cfg, contacts)
}

func (s *Server) persistLockedCopy(cfg config.Config, contacts []config.Contact) error {
	if s.opts.ConfigPath != "" {
		if err := config.SaveConfig(s.opts.ConfigPath, cfg); err != nil {
			return err
		}
	}
	if s.opts.ContactsPath != "" {
		if err := config.SaveContacts(s.opts.ContactsPath, contacts); err != nil {
			return err
		}
	}
	if s.opts.OnUpdated != nil {
		s.opts.OnUpdated(cfg, contacts)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
