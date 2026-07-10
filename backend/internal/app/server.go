package app

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"app-video/backend/internal/room"

	"github.com/gorilla/websocket"
)

type Config struct {
	Port           string
	PublicHost     string
	VideoDir       string
	FFmpegPath     string
	AllowedOrigins string
	RoomTTL        time.Duration
}

const (
	syncToleranceSeconds = 0.7
	syncFreshWindow      = 4 * time.Second
	defaultRoomTTL       = 30 * time.Minute
	probeTimeout         = 5 * time.Second
	previewTimeout       = 15 * time.Second
	previewConcurrency   = 2
	transcodeTimeout     = 6 * time.Hour
	mediaWriteTimeout    = 6 * time.Hour
)

func ConfigFromEnv() Config {
	return Config{
		Port:           env("PORT", "8080"),
		PublicHost:     os.Getenv("PUBLIC_HOST"),
		VideoDir:       env("VIDEO_DIR", "./videos"),
		FFmpegPath:     env("FFMPEG_PATH", "ffmpeg"),
		AllowedOrigins: os.Getenv("ALLOWED_ORIGINS"),
		RoomTTL:        durationEnv("ROOM_TTL", defaultRoomTTL),
	}
}

type Server struct {
	cfg            Config
	upgrader       websocket.Upgrader
	allowedOrigins map[string]struct{}
	previewSem     chan struct{}

	mu           sync.Mutex
	rooms        map[string]*RoomSession
	publicHostMu sync.Mutex
	publicHost   string
	durationMu   sync.Mutex
	durations    map[durationCacheKey]float64
	transcodeMu  sync.Mutex
}

type RoomSession struct {
	mu         sync.Mutex
	state      room.State
	token      string
	clients    map[string]*Client
	chat       []ChatMessage
	events     []RoomEvent
	emptyTimer *time.Timer
	closed     bool
	server     *Server
}

type Client struct {
	id            string
	name          string
	conn          *websocket.Conn
	send          chan any
	room          *RoomSession
	shareURL      string
	syncOffset    float64
	syncUpdatedAt time.Time
}

type Video struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Size     int64   `json:"size"`
	ModTime  int64   `json:"modTime"`
	Duration float64 `json:"duration"`
}

type ChatMessage struct {
	ID     string `json:"id"`
	UserID string `json:"userId"`
	Name   string `json:"name"`
	Text   string `json:"text"`
	SentAt int64  `json:"sentAt"`
}

type RoomEvent struct {
	ID       string  `json:"id"`
	UserID   string  `json:"userId"`
	Name     string  `json:"name"`
	Action   string  `json:"action"`
	From     float64 `json:"from"`
	Position float64 `json:"position"`
	SentAt   int64   `json:"sentAt"`
}

type RoomUser struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	OffsetSeconds float64 `json:"offsetSeconds"`
	SyncStatus    string  `json:"syncStatus"`
}

type wsIn struct {
	Type    string   `json:"type"`
	Action  string   `json:"action,omitempty"`
	Time    *float64 `json:"time,omitempty"`
	VideoID string   `json:"videoId,omitempty"`
	Text    string   `json:"text,omitempty"`
}

type durationCacheKey struct {
	size    int64
	modTime int64
}

func NewServer(cfg Config) *Server {
	cfg = normalizeConfig(cfg)
	s := &Server{
		cfg:            cfg,
		rooms:          map[string]*RoomSession{},
		allowedOrigins: parseAllowedOrigins(cfg.AllowedOrigins),
		previewSem:     make(chan struct{}, previewConcurrency),
		durations:      map[durationCacheKey]float64{},
	}
	s.upgrader = websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return s.allowOrigin(r.Header.Get("Origin"), r.Host)
		},
	}
	return s
}

func (s *Server) ListenAndServe() error {
	if err := os.MkdirAll(s.cfg.VideoDir, 0755); err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/videos", s.handleVideos)
	mux.HandleFunc("/api/rooms", s.handleRooms)
	mux.HandleFunc("/api/rooms/", s.handleRoom)
	mux.HandleFunc("/api/ws", s.handleWS)
	mux.HandleFunc("/api/preview-frame/", s.handlePreviewFrame)
	mux.HandleFunc("/media/", s.handleMedia)
	mux.HandleFunc("/", s.handleSPA)

	addr := ":" + s.cfg.Port
	log.Printf("listening on http://localhost%s", addr)
	log.Printf("videos: %s", s.cfg.VideoDir)
	server := &http.Server{
		Addr:              addr,
		Handler:           s.cors(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      mediaWriteTimeout,
		IdleTimeout:       2 * time.Minute,
	}
	return server.ListenAndServe()
}

func (s *Server) handleVideos(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	videos, err := s.listVideos()
	writeJSON(w, map[string]any{"videos": videos, "error": errString(err)})
}

func (s *Server) handleRooms(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		VideoID string `json:"videoId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if _, err := s.videoPath(body.VideoID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	id := s.newRoomID()
	token := randomRoomToken()
	now := time.Now()
	session := &RoomSession{
		state: room.State{
			RoomID:    id,
			VideoID:   body.VideoID,
			UpdatedAt: now,
			Version:   1,
			LastEvent: "room-created",
		},
		token:   token,
		clients: map[string]*Client{},
		chat:    []ChatMessage{},
		events:  []RoomEvent{},
		server:  s,
	}

	s.mu.Lock()
	s.rooms[id] = session
	s.mu.Unlock()
	session.scheduleEmptyCleanup()

	writeJSON(w, map[string]any{
		"roomId":   id,
		"token":    token,
		"shareUrl": s.shareURL(r, id, token),
		"state":    session.snapshot(),
	})
}

func (s *Server) handleRoom(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/rooms/")
	session, ok := s.authorizedRoom(w, r, id)
	if !ok {
		return
	}
	writeJSON(w, map[string]any{
		"state":    session.snapshot(),
		"users":    session.users(),
		"shareUrl": s.shareURL(r, id, session.token),
	})
}

func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	videoID, err := urlPathUnescape(strings.TrimPrefix(r.URL.Path, "/media/"))
	if err != nil {
		http.Error(w, "invalid media path", http.StatusBadRequest)
		return
	}
	if !s.authorizeMediaRequest(w, r, videoID) {
		return
	}
	path, err := s.videoPath(videoID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	mediaPath, err := s.browserMediaPath(r.Context(), videoID, path, info)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if isMKV(videoID) {
		w.Header().Set("Content-Type", "video/mp4")
	}
	http.ServeFile(w, r, mediaPath)
}

func (s *Server) handlePreviewFrame(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	videoID, err := urlPathUnescape(strings.TrimPrefix(r.URL.Path, "/api/preview-frame/"))
	if err != nil {
		http.Error(w, "invalid preview path", http.StatusBadRequest)
		return
	}
	videoPath, err := s.videoPath(videoID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if !s.authorizeMediaRequest(w, r, videoID) {
		return
	}
	info, err := os.Stat(videoPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	duration := s.probeDuration(videoPath, info)
	second := clampPreviewSecond(previewSecond(r.URL.Query().Get("t")), duration)
	cacheDir := filepath.Join(os.TempDir(), "app-video-preview-frames", previewCacheKey(videoID, info))
	framePath := filepath.Join(cacheDir, fmt.Sprintf("%08d.jpg", second))
	if stat, err := os.Stat(framePath); err == nil && stat.Size() > 0 {
		servePreviewFrame(w, r, framePath)
		return
	}
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if err := s.acquirePreviewSlot(r.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer s.releasePreviewSlot()

	tmpPath := filepath.Join(cacheDir, fmt.Sprintf("%08d-%s.tmp.jpg", second, randomID()))
	fastSeek := max(0, second-2)
	preciseSeek := second - fastSeek
	ctx, cancel := context.WithTimeout(r.Context(), previewTimeout)
	defer cancel()
	cmd := exec.CommandContext(
		ctx,
		s.cfg.FFmpegPath,
		"-hide_banner",
		"-loglevel",
		"error",
		"-ss",
		strconv.Itoa(fastSeek),
		"-i",
		videoPath,
		"-ss",
		strconv.Itoa(preciseSeek),
		"-map",
		"0:v:0",
		"-frames:v",
		"1",
		"-an",
		"-sn",
		"-vf",
		"scale=320:-2",
		"-q:v",
		"5",
		"-y",
		tmpPath,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		_ = os.Remove(tmpPath)
		message := strings.TrimSpace(string(out))
		if message == "" {
			message = err.Error()
		}
		if ctx.Err() == context.DeadlineExceeded {
			message = "preview generation timed out"
		}
		http.Error(w, message, http.StatusInternalServerError)
		return
	}
	if err := os.Rename(tmpPath, framePath); err != nil {
		_ = os.Remove(tmpPath)
		if stat, statErr := os.Stat(framePath); statErr == nil && stat.Size() > 0 {
			servePreviewFrame(w, r, framePath)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	servePreviewFrame(w, r, framePath)
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	roomID := r.URL.Query().Get("room")
	session, ok := s.authorizedRoom(w, r, roomID)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	client := &Client{
		id:       randomID(),
		name:     name,
		conn:     conn,
		send:     make(chan any, 32),
		room:     session,
		shareURL: s.shareURL(r, roomID, session.token),
	}
	if !session.addClient(client) {
		_ = conn.Close()
		return
	}
	go client.writeLoop()
	client.readLoop()
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		http.NotFound(w, r)
		return
	}
	dist := firstExistingDir("frontend/dist", "../frontend/dist")
	if dist == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("Frontend build not found. Run: cd frontend && npm install && npm run build"))
		return
	}
	path := filepath.Join(dist, filepath.Clean(strings.TrimPrefix(r.URL.Path, "/")))
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		http.ServeFile(w, r, path)
		return
	}
	mime.AddExtensionType(".js", "text/javascript")
	http.ServeFile(w, r, filepath.Join(dist, "index.html"))
}

func (c *Client) readLoop() {
	defer c.room.removeClient(c.id)
	for {
		var msg wsIn
		if err := c.conn.ReadJSON(&msg); err != nil {
			return
		}
		c.room.handleMessage(c, msg)
	}
}

func (c *Client) writeLoop() {
	defer c.conn.Close()
	for msg := range c.send {
		if err := c.conn.WriteJSON(msg); err != nil {
			return
		}
	}
}

func (r *RoomSession) addClient(c *Client) bool {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return false
	}
	r.stopEmptyTimerLocked()
	r.clients[c.id] = c
	snapshot := r.state.Snapshot(time.Now())
	users := r.usersLocked()
	chat := append([]ChatMessage(nil), r.chat...)
	events := append([]RoomEvent(nil), r.events...)
	shareURL := c.shareURL
	if shareURL == "" {
		shareURL = r.server.publicShareURL(r.state.RoomID, r.token)
	}
	r.mu.Unlock()

	c.sendCriticalJSON(map[string]any{
		"type":     "hello",
		"clientId": c.id,
		"state":    snapshot,
		"users":    users,
		"videos":   mustVideos(r.server),
		"shareUrl": shareURL,
		"chat":     chat,
		"events":   events,
	})
	r.broadcast(map[string]any{"type": "users", "users": r.users()})
	return true
}

func (r *RoomSession) removeClient(id string) {
	r.mu.Lock()
	client := r.clients[id]
	if client == nil {
		r.mu.Unlock()
		return
	}
	delete(r.clients, id)
	empty := len(r.clients) == 0 && !r.closed
	if empty {
		r.scheduleEmptyCleanupLocked()
	}
	r.mu.Unlock()

	if client != nil {
		close(client.send)
		if client.conn != nil {
			_ = client.conn.Close()
		}
	}
	r.broadcast(map[string]any{"type": "users", "users": r.users()})
}

func (r *RoomSession) handleMessage(c *Client, msg wsIn) {
	switch msg.Type {
	case "control":
		r.control(c, msg)
	case "sync-request":
		c.sendCriticalJSON(map[string]any{"type": "state", "state": r.snapshot()})
	case "chat":
		r.chatMessage(c, msg.Text)
	case "sync-status":
		r.syncStatus(c, msg)
	}
}

func (r *RoomSession) syncStatus(c *Client, msg wsIn) {
	if msg.Time == nil || math.IsNaN(*msg.Time) || math.IsInf(*msg.Time, 0) {
		return
	}

	now := time.Now()
	r.mu.Lock()
	if r.clients[c.id] == nil {
		r.mu.Unlock()
		return
	}

	position := max(0, *msg.Time)
	expected := r.state.EffectiveTime(now)
	c.syncOffset = position - expected
	c.syncUpdatedAt = now
	users := r.usersLocked()
	r.mu.Unlock()

	r.broadcast(map[string]any{"type": "users", "users": users})
}

func (r *RoomSession) chatMessage(c *Client, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if len(text) > 500 {
		text = text[:500]
	}
	msg := ChatMessage{
		ID:     randomID(),
		UserID: c.id,
		Name:   c.name,
		Text:   text,
		SentAt: time.Now().UnixMilli(),
	}

	r.mu.Lock()
	r.chat = append(r.chat, msg)
	if len(r.chat) > 80 {
		r.chat = r.chat[len(r.chat)-80:]
	}
	r.mu.Unlock()

	r.broadcast(map[string]any{"type": "chat", "message": msg})
}

func (r *RoomSession) control(c *Client, msg wsIn) {
	if err := r.validateControl(msg); err != nil {
		c.sendJSON(map[string]any{"type": "error", "message": err.Error()})
		return
	}

	now := time.Now()

	r.mu.Lock()
	effective := r.state.EffectiveTime(now)
	from := effective
	r.state.Error = ""
	r.state.UpdatedBy = c.name
	r.state.UpdatedAt = now
	r.state.Version++
	r.state.LastEvent = msg.Action

	switch msg.Action {
	case "play":
		r.state.CurrentTime = normalizedControlTime(msg, effective)
		r.state.IsPlaying = true
	case "pause":
		r.state.CurrentTime = normalizedControlTime(msg, effective)
		r.state.IsPlaying = false
	case "seek":
		r.state.CurrentTime = normalizedControlTime(msg, effective)
	case "restart":
		r.state.CurrentTime = 0
	case "changeVideo":
		r.state.VideoID = msg.VideoID
		r.state.CurrentTime = 0
	}
	snapshot := r.state.Snapshot(now)
	event := RoomEvent{
		ID:       randomID(),
		UserID:   c.id,
		Name:     c.name,
		Action:   msg.Action,
		From:     from,
		Position: r.state.CurrentTime,
		SentAt:   now.UnixMilli(),
	}
	r.events = append(r.events, event)
	if len(r.events) > 40 {
		r.events = r.events[len(r.events)-40:]
	}
	r.mu.Unlock()

	r.broadcast(map[string]any{"type": "state", "state": snapshot})
	r.broadcast(map[string]any{"type": "event", "event": event})
}

func (r *RoomSession) snapshot() room.Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.Snapshot(time.Now())
}

func (r *RoomSession) users() []RoomUser {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.usersLocked()
}

func (r *RoomSession) usersLocked() []RoomUser {
	now := time.Now()
	users := make([]RoomUser, 0, len(r.clients))
	for _, c := range r.clients {
		offset := roundOffset(c.syncOffset)
		status := "unknown"
		if !c.syncUpdatedAt.IsZero() && now.Sub(c.syncUpdatedAt) <= syncFreshWindow {
			if math.Abs(c.syncOffset) <= syncToleranceSeconds {
				status = "synced"
			} else {
				status = "drift"
			}
		}
		users = append(users, RoomUser{
			ID:            c.id,
			Name:          c.name,
			OffsetSeconds: offset,
			SyncStatus:    status,
		})
	}
	sort.Slice(users, func(i, j int) bool {
		return strings.ToLower(users[i].Name) < strings.ToLower(users[j].Name)
	})
	return users
}

func (r *RoomSession) broadcastState() {
	r.broadcast(map[string]any{"type": "state", "state": r.snapshot()})
}

func (r *RoomSession) broadcast(msg any) {
	critical := isCriticalMessage(msg)
	r.mu.Lock()
	clients := make([]*Client, 0, len(r.clients))
	for _, client := range r.clients {
		clients = append(clients, client)
	}
	r.mu.Unlock()
	for _, client := range clients {
		if critical {
			client.sendCriticalJSON(msg)
			continue
		}
		client.sendJSON(msg)
	}
}

func (c *Client) sendJSON(msg any) {
	defer func() { _ = recover() }()
	select {
	case c.send <- msg:
	default:
	}
}

func (c *Client) sendCriticalJSON(msg any) {
	defer func() { _ = recover() }()
	select {
	case c.send <- msg:
	default:
		c.room.removeClient(c.id)
	}
}

func isCriticalMessage(msg any) bool {
	m, ok := msg.(map[string]any)
	if !ok {
		return false
	}
	msgType, _ := m["type"].(string)
	switch msgType {
	case "state", "users", "event":
		return true
	default:
		return false
	}
}

func (r *RoomSession) validateControl(msg wsIn) error {
	if msg.Time != nil && !validPlaybackTime(*msg.Time) {
		return errors.New("invalid playback time")
	}

	switch msg.Action {
	case "play", "pause", "seek", "restart":
		return nil
	case "changeVideo":
		if _, err := r.server.videoPath(msg.VideoID); err != nil {
			return err
		}
		return nil
	default:
		return errors.New("unknown action")
	}
}

func validPlaybackTime(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func normalizedControlTime(msg wsIn, fallback float64) float64 {
	value := fallback
	if msg.Time != nil {
		value = *msg.Time
	}
	if !validPlaybackTime(value) || value < 0 {
		return 0
	}
	return value
}

func (r *RoomSession) stopEmptyTimerLocked() {
	if r.emptyTimer != nil {
		r.emptyTimer.Stop()
		r.emptyTimer = nil
	}
}

func (r *RoomSession) scheduleEmptyCleanup() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scheduleEmptyCleanupLocked()
}

func (r *RoomSession) scheduleEmptyCleanupLocked() {
	if r.closed || r.server.cfg.RoomTTL <= 0 {
		return
	}
	r.stopEmptyTimerLocked()
	roomID := r.state.RoomID
	ttl := r.server.cfg.RoomTTL
	r.emptyTimer = time.AfterFunc(ttl, func() {
		r.server.removeRoomIfEmpty(roomID, r)
	})
}

func (s *Server) removeRoomIfEmpty(roomID string, session *RoomSession) {
	s.mu.Lock()
	if s.rooms[roomID] != session {
		s.mu.Unlock()
		return
	}

	session.mu.Lock()
	if session.closed || len(session.clients) > 0 {
		session.mu.Unlock()
		s.mu.Unlock()
		return
	}
	session.closed = true
	session.stopEmptyTimerLocked()
	session.mu.Unlock()

	delete(s.rooms, roomID)
	s.mu.Unlock()
}

func (s *Server) getRoom(id string) *RoomSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rooms[id]
}

func (s *Server) authorizedRoom(w http.ResponseWriter, r *http.Request, roomID string) (*RoomSession, bool) {
	session := s.getRoom(roomID)
	if session == nil {
		http.Error(w, "room not found", http.StatusNotFound)
		return nil, false
	}
	if !session.validToken(roomToken(r)) {
		http.Error(w, "invalid room token", http.StatusForbidden)
		return nil, false
	}
	return session, true
}

func (s *Server) authorizeMediaRequest(w http.ResponseWriter, r *http.Request, videoID string) bool {
	roomID := r.URL.Query().Get("room")
	token := roomToken(r)
	if roomID == "" || token == "" {
		http.Error(w, "room and token required for media", http.StatusForbidden)
		return false
	}
	session, ok := s.authorizedRoom(w, r, roomID)
	if !ok {
		return false
	}
	if !session.hasVideo(videoID) {
		http.Error(w, "media does not belong to room", http.StatusForbidden)
		return false
	}
	return true
}

func (r *RoomSession) validToken(token string) bool {
	if token == "" || r.token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(r.token)) == 1
}

func (r *RoomSession) hasVideo(videoID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.VideoID == videoID
}

func roomToken(r *http.Request) string {
	if token := strings.TrimSpace(r.URL.Query().Get("token")); token != "" {
		return token
	}
	return strings.TrimSpace(r.Header.Get("X-Room-Token"))
}

func (s *Server) newRoomID() string {
	for {
		id := randomRoomID()
		s.mu.Lock()
		_, exists := s.rooms[id]
		s.mu.Unlock()
		if !exists {
			return id
		}
	}
}

func (s *Server) listVideos() ([]Video, error) {
	entries, err := os.ReadDir(s.cfg.VideoDir)
	if err != nil {
		return nil, err
	}
	videos := []Video{}
	for _, entry := range entries {
		if entry.IsDir() || !allowedVideo(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		path := filepath.Join(s.cfg.VideoDir, entry.Name())
		videos = append(videos, Video{
			ID:       entry.Name(),
			Name:     entry.Name(),
			Size:     info.Size(),
			ModTime:  info.ModTime().UnixMilli(),
			Duration: s.probeDuration(path, info),
		})
	}
	return videos, nil
}

func (s *Server) probeDuration(path string, info os.FileInfo) float64 {
	key := durationCacheKey{size: info.Size(), modTime: info.ModTime().UnixNano()}
	s.durationMu.Lock()
	if s.durations == nil {
		s.durations = map[durationCacheKey]float64{}
	}
	if duration, ok := s.durations[key]; ok {
		s.durationMu.Unlock()
		return duration
	}
	s.durationMu.Unlock()

	ffprobe := s.ffprobePath()
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		s.cacheDuration(key, 0)
		return 0
	}
	duration, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || math.IsNaN(duration) || math.IsInf(duration, 0) || duration < 0 {
		s.cacheDuration(key, 0)
		return 0
	}
	s.cacheDuration(key, duration)
	return duration
}

func (s *Server) cacheDuration(key durationCacheKey, duration float64) {
	s.durationMu.Lock()
	defer s.durationMu.Unlock()
	if s.durations == nil {
		s.durations = map[durationCacheKey]float64{}
	}
	s.durations[key] = duration
}

func (s *Server) browserMediaPath(ctx context.Context, videoID string, path string, info os.FileInfo) (string, error) {
	if !isMKV(videoID) {
		return path, nil
	}
	return s.cachedMP4(ctx, videoID, path, info)
}

func (s *Server) cachedMP4(ctx context.Context, videoID string, inputPath string, info os.FileInfo) (string, error) {
	cacheDir := filepath.Join(os.TempDir(), "app-video-transcoded-media")
	outputPath := filepath.Join(cacheDir, previewCacheKey(videoID, info)+".mp4")
	if stat, err := os.Stat(outputPath); err == nil && stat.Size() > 0 {
		return outputPath, nil
	}

	s.transcodeMu.Lock()
	defer s.transcodeMu.Unlock()
	if stat, err := os.Stat(outputPath); err == nil && stat.Size() > 0 {
		return outputPath, nil
	}
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		return "", err
	}

	tmpPath := filepath.Join(cacheDir, previewCacheKey(videoID, info)+"-"+randomID()+".tmp.mp4")
	transcodeCtx, cancel := context.WithTimeout(ctx, transcodeTimeout)
	defer cancel()
	if err := s.writeBrowserMP4(transcodeCtx, inputPath, tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, outputPath); err != nil {
		_ = os.Remove(tmpPath)
		if stat, statErr := os.Stat(outputPath); statErr == nil && stat.Size() > 0 {
			return outputPath, nil
		}
		return "", err
	}
	return outputPath, nil
}

func (s *Server) writeBrowserMP4(ctx context.Context, inputPath string, outputPath string) error {
	args := []string{
		"-hide_banner",
		"-loglevel",
		"error",
		"-i",
		inputPath,
		"-map",
		"0:v:0",
		"-map",
		"0:a:0?",
		"-c:v",
		"copy",
		"-c:a",
		"aac",
		"-b:a",
		"160k",
		"-movflags",
		"+faststart",
		"-y",
		outputPath,
	}
	if !s.canCopyVideo(inputPath) {
		args = []string{
			"-hide_banner",
			"-loglevel",
			"error",
			"-i",
			inputPath,
			"-map",
			"0:v:0",
			"-map",
			"0:a:0?",
			"-c:v",
			"libx264",
			"-preset",
			"veryfast",
			"-crf",
			"20",
			"-pix_fmt",
			"yuv420p",
			"-c:a",
			"aac",
			"-b:a",
			"160k",
			"-movflags",
			"+faststart",
			"-y",
			outputPath,
		}
	}
	out, err := exec.CommandContext(ctx, s.cfg.FFmpegPath, args...).CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(out))
		if message == "" {
			message = err.Error()
		}
		if ctx.Err() == context.DeadlineExceeded {
			message = "mkv conversion timed out"
		}
		return errors.New(message)
	}
	return nil
}

func (s *Server) canCopyVideo(path string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	out, err := exec.CommandContext(
		ctx,
		s.ffprobePath(),
		"-v",
		"error",
		"-select_streams",
		"v:0",
		"-show_entries",
		"stream=codec_name",
		"-of",
		"default=noprint_wrappers=1:nokey=1",
		path,
	).Output()
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(string(out)), "h264")
}

func (s *Server) ffprobePath() string {
	dir := filepath.Dir(s.cfg.FFmpegPath)
	name := "ffprobe"
	if strings.HasSuffix(strings.ToLower(s.cfg.FFmpegPath), ".exe") {
		name = "ffprobe.exe"
	}
	if dir != "." && dir != "" {
		return filepath.Join(dir, name)
	}
	return name
}

func (s *Server) videoPath(videoID string) (string, error) {
	if videoID == "" || filepath.Base(videoID) != videoID {
		return "", errors.New("invalid video id")
	}
	if !allowedVideo(videoID) {
		return "", errors.New("unsupported video extension")
	}
	path := filepath.Join(s.cfg.VideoDir, videoID)
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("video not found: %s", videoID)
	}
	if info.IsDir() {
		return "", errors.New("video id points to a directory")
	}
	return path, nil
}

func (s *Server) shareURL(r *http.Request, roomID string, token string) string {
	if s.cfg.PublicHost != "" {
		return s.publicShareURL(roomID, token)
	}
	if origin := s.shareOrigin(r); origin != "" {
		return addTokenParam(origin+"/r/"+roomID, token)
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return addTokenParam(fmt.Sprintf("%s://%s/r/%s", scheme, r.Host, roomID), token)
}

func (s *Server) shareOrigin(r *http.Request) string {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" || !s.allowOrigin(origin, r.Host) {
		return ""
	}
	normalized, _, err := normalizeOrigin(origin)
	if err != nil {
		return ""
	}
	return normalized
}

func (s *Server) publicShareURL(roomID string, token string) string {
	host := s.cfg.PublicHost
	if host == "" {
		host = s.detectPublicHost()
	}
	if host == "" {
		host = "localhost:" + s.cfg.Port
	}
	return addTokenParam(withScheme(host)+"/r/"+roomID, token)
}

func (s *Server) detectPublicHost() string {
	s.publicHostMu.Lock()
	defer s.publicHostMu.Unlock()
	if s.publicHost != "" {
		return s.publicHost
	}

	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("https://api.ipify.org")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil {
		return ""
	}
	ip := strings.TrimSpace(string(body))
	if net.ParseIP(ip) == nil {
		return ""
	}
	s.publicHost = net.JoinHostPort(ip, s.cfg.Port)
	return s.publicHost
}

func withScheme(host string) string {
	if strings.HasPrefix(host, "http://") || strings.HasPrefix(host, "https://") {
		return strings.TrimRight(host, "/")
	}
	return "http://" + strings.TrimRight(host, "/")
}

func addTokenParam(rawURL string, token string) string {
	if token == "" {
		return rawURL
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	query := parsed.Query()
	query.Set("token", token)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func (s *Server) allowOrigin(origin string, requestHost string) bool {
	if origin == "" {
		return true
	}
	normalized, parsed, err := normalizeOrigin(origin)
	if err != nil {
		return false
	}
	if _, ok := s.allowedOrigins[normalized]; ok {
		return true
	}
	if len(s.allowedOrigins) > 0 {
		return false
	}
	if sameHost(parsed.Host, requestHost) {
		return true
	}
	hostname := parsed.Hostname()
	if isLocalHost(hostname) || isPrivateHost(hostname) {
		return true
	}
	return s.matchesPublicHost(hostname)
}

func parseAllowedOrigins(raw string) map[string]struct{} {
	allowed := map[string]struct{}{}
	for _, part := range strings.Split(raw, ",") {
		origin := strings.TrimSpace(part)
		if origin == "" {
			continue
		}
		normalized, _, err := normalizeOrigin(origin)
		if err != nil {
			continue
		}
		allowed[normalized] = struct{}{}
	}
	return allowed
}

func normalizeOrigin(origin string) (string, *url.URL, error) {
	parsed, err := url.Parse(origin)
	if err != nil {
		return "", nil, err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", nil, errors.New("unsupported origin scheme")
	}
	if parsed.Host == "" {
		return "", nil, errors.New("origin missing host")
	}
	normalized := strings.ToLower(parsed.Scheme + "://" + parsed.Host)
	return strings.TrimRight(normalized, "/"), parsed, nil
}

func sameHost(a string, b string) bool {
	return strings.EqualFold(trimDefaultPort(a), trimDefaultPort(b))
}

func trimDefaultPort(host string) string {
	hostname, port, err := net.SplitHostPort(host)
	if err != nil {
		return strings.ToLower(strings.Trim(host, "[]"))
	}
	if port == "80" || port == "443" {
		return strings.ToLower(strings.Trim(hostname, "[]"))
	}
	return strings.ToLower(net.JoinHostPort(strings.Trim(hostname, "[]"), port))
}

func isLocalHost(host string) bool {
	host = strings.Trim(strings.ToLower(host), "[]")
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func isPrivateHost(host string) bool {
	host = strings.Trim(strings.ToLower(host), "[]")
	if strings.HasSuffix(host, ".local") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast() || isSharedIPv4(ip))
}

func isSharedIPv4(ip net.IP) bool {
	ipv4 := ip.To4()
	if ipv4 == nil {
		return false
	}
	return ipv4[0] == 100 && ipv4[1] >= 64 && ipv4[1] <= 127
}

func (s *Server) matchesPublicHost(host string) bool {
	publicHost := s.cfg.PublicHost
	if publicHost == "" {
		publicHost = s.detectPublicHost()
	}
	if publicHost == "" {
		return false
	}
	return strings.EqualFold(hostOnly(publicHost), strings.Trim(strings.ToLower(host), "[]"))
}

func hostOnly(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if strings.Contains(value, "://") {
		parsed, err := url.Parse(value)
		if err == nil {
			value = parsed.Host
		}
	}
	if hostname, _, err := net.SplitHostPort(value); err == nil {
		value = hostname
	}
	return strings.Trim(strings.ToLower(value), "[]")
}

func allowedVideo(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".webm", ".m4v", ".mkv":
		return true
	default:
		return false
	}
}

func isMKV(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".mkv")
}

func previewSecond(raw string) int {
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0
	}
	return int(math.Floor(seconds))
}

func clampPreviewSecond(second int, duration float64) int {
	if duration <= 0 || math.IsNaN(duration) || math.IsInf(duration, 0) {
		return second
	}
	maxSecond := int(math.Floor(duration))
	if maxSecond < 0 {
		maxSecond = 0
	}
	if second > maxSecond {
		return maxSecond
	}
	return second
}

func (s *Server) acquirePreviewSlot(ctx context.Context) error {
	if s.previewSem == nil {
		return nil
	}
	select {
	case s.previewSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) releasePreviewSlot() {
	if s.previewSem == nil {
		return
	}
	select {
	case <-s.previewSem:
	default:
	}
}

func roundOffset(value float64) float64 {
	if math.Abs(value) < 0.05 {
		return 0
	}
	return math.Round(value*10) / 10
}

func previewCacheKey(videoID string, info os.FileInfo) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("preview-v1:%s:%d:%d", videoID, info.ModTime().UnixNano(), info.Size())))
	key := hex.EncodeToString(sum[:])
	return key[:16]
}

func servePreviewFrame(w http.ResponseWriter, r *http.Request, path string) {
	w.Header().Set("Cache-Control", "public, max-age=604800, immutable")
	w.Header().Set("Content-Type", "image/jpeg")
	http.ServeFile(w, r, path)
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			if !s.allowOrigin(origin, r.Host) {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Room-Token")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func durationEnv(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func normalizeConfig(cfg Config) Config {
	if cfg.Port == "" {
		cfg.Port = "8080"
	}
	if cfg.VideoDir == "" {
		cfg.VideoDir = "./videos"
	}
	if cfg.FFmpegPath == "" {
		cfg.FFmpegPath = "ffmpeg"
	}
	if cfg.RoomTTL <= 0 {
		cfg.RoomTTL = defaultRoomTTL
	}
	return cfg
}

func randomID() string {
	var b [9]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func randomRoomToken() string {
	var b [18]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func randomRoomID() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	var b [7]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	out := make([]byte, len(b))
	for i, value := range b {
		out[i] = alphabet[int(value)%len(alphabet)]
	}
	return string(out)
}

func firstExistingDir(candidates ...string) string {
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return ""
}

func mustVideos(s *Server) []Video {
	videos, _ := s.listVideos()
	return videos
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func urlPathUnescape(value string) (string, error) {
	return url.PathUnescape(value)
}
