package app

import (
	"crypto/rand"
	"crypto/sha1"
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

	"app-video/backend/internal/media"
	"app-video/backend/internal/room"

	"github.com/gorilla/websocket"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

type Config struct {
	Port         string
	PublicHost   string
	VideoDir     string
	STUNURL      string
	TURNURL      string
	TURNUsername string
	TURNPassword string
	FFmpegPath   string
}

const (
	syncToleranceSeconds = 0.7
	syncFreshWindow      = 4 * time.Second
)

func ConfigFromEnv() Config {
	return Config{
		Port:         env("PORT", "8080"),
		PublicHost:   os.Getenv("PUBLIC_HOST"),
		VideoDir:     env("VIDEO_DIR", "./videos"),
		STUNURL:      env("STUN_URL", "stun:stun.l.google.com:19302"),
		TURNURL:      os.Getenv("TURN_URL"),
		TURNUsername: os.Getenv("TURN_USERNAME"),
		TURNPassword: os.Getenv("TURN_PASSWORD"),
		FFmpegPath:   env("FFMPEG_PATH", "ffmpeg"),
	}
}

type Server struct {
	cfg      Config
	upgrader websocket.Upgrader

	mu           sync.Mutex
	rooms        map[string]*RoomSession
	publicHostMu sync.Mutex
	publicHost   string
}

type RoomSession struct {
	mu       sync.Mutex
	state    room.State
	clients  map[string]*Client
	peers    map[string]*Peer
	chat     []ChatMessage
	events   []RoomEvent
	streamer *media.Streamer
	videoRTP *media.RTPRewriter
	audioRTP *media.RTPRewriter
	server   *Server
}

type Client struct {
	id            string
	name          string
	conn          *websocket.Conn
	send          chan any
	room          *RoomSession
	syncOffset    float64
	syncUpdatedAt time.Time
}

type Peer struct {
	pc    *webrtc.PeerConnection
	video *webrtc.TrackLocalStaticRTP
	audio *webrtc.TrackLocalStaticRTP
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
	SDP     string   `json:"sdp,omitempty"`
	Text    string   `json:"text,omitempty"`
}

func NewServer(cfg Config) *Server {
	return &Server{
		cfg:   cfg,
		rooms: map[string]*RoomSession{},
		upgrader: websocket.Upgrader{
			CheckOrigin: func(*http.Request) bool { return true },
		},
	}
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
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/preview-frame/", s.handlePreviewFrame)
	mux.HandleFunc("/media/", s.handleMedia)
	mux.HandleFunc("/", s.handleSPA)

	addr := ":" + s.cfg.Port
	log.Printf("listening on http://localhost%s", addr)
	log.Printf("videos: %s", s.cfg.VideoDir)
	return http.ListenAndServe(addr, cors(mux))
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
	now := time.Now()
	session := &RoomSession{
		state: room.State{
			RoomID:    id,
			VideoID:   body.VideoID,
			UpdatedAt: now,
			Version:   1,
			LastEvent: "room-created",
		},
		clients:  map[string]*Client{},
		peers:    map[string]*Peer{},
		chat:     []ChatMessage{},
		events:   []RoomEvent{},
		videoRTP: media.NewRTPRewriter(3000),
		audioRTP: media.NewRTPRewriter(960),
		server:   s,
	}
	session.streamer = media.NewStreamer(s.cfg.FFmpegPath, session.writeRTP, session.streamError)

	s.mu.Lock()
	s.rooms[id] = session
	s.mu.Unlock()

	writeJSON(w, map[string]any{
		"roomId":   id,
		"shareUrl": s.shareURL(r, id),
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
	session := s.getRoom(id)
	if session == nil {
		http.Error(w, "room not found", http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]any{
		"state":    session.snapshot(),
		"users":    session.users(),
		"shareUrl": s.shareURL(r, id),
	})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"iceServers": s.iceServersForClient()})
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
	path, err := s.videoPath(videoID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	http.ServeFile(w, r, path)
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
	info, err := os.Stat(videoPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	second := previewSecond(r.URL.Query().Get("t"))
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

	tmpPath := filepath.Join(cacheDir, fmt.Sprintf("%08d-%s.tmp.jpg", second, randomID()))
	fastSeek := max(0, second-2)
	preciseSeek := second - fastSeek
	cmd := exec.Command(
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
	session := s.getRoom(roomID)
	if session == nil {
		http.Error(w, "room not found", http.StatusNotFound)
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}
	client := &Client{
		id:   randomID(),
		name: name,
		conn: conn,
		send: make(chan any, 32),
		room: session,
	}
	session.addClient(client)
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

func (r *RoomSession) addClient(c *Client) {
	r.mu.Lock()
	r.clients[c.id] = c
	snapshot := r.state.Snapshot(time.Now())
	users := r.usersLocked()
	chat := append([]ChatMessage(nil), r.chat...)
	events := append([]RoomEvent(nil), r.events...)
	r.mu.Unlock()

	c.sendJSON(map[string]any{
		"type":       "hello",
		"clientId":   c.id,
		"state":      snapshot,
		"users":      users,
		"videos":     mustVideos(r.server),
		"shareUrl":   r.server.publicShareURL(r.state.RoomID),
		"iceServers": r.server.iceServersForClient(),
		"chat":       chat,
		"events":     events,
	})
	r.broadcast(map[string]any{"type": "users", "users": r.users()})
}

func (r *RoomSession) removeClient(id string) {
	r.mu.Lock()
	client := r.clients[id]
	delete(r.clients, id)
	peer := r.peers[id]
	delete(r.peers, id)
	empty := len(r.clients) == 0
	r.mu.Unlock()

	if client != nil {
		close(client.send)
		_ = client.conn.Close()
	}
	if peer != nil {
		_ = peer.pc.Close()
	}
	if empty {
		r.streamer.Stop()
	}
	r.broadcast(map[string]any{"type": "users", "users": r.users()})
}

func (r *RoomSession) handleMessage(c *Client, msg wsIn) {
	switch msg.Type {
	case "control":
		r.control(c, msg)
	case "webrtc-offer":
		if err := r.setupPeer(c, msg.SDP); err != nil {
			c.sendJSON(map[string]any{"type": "error", "message": err.Error()})
		}
	case "sync-request":
		c.sendJSON(map[string]any{"type": "state", "state": r.snapshot()})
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
		r.state.CurrentTime = controlTime(msg, effective)
		r.state.IsPlaying = true
	case "pause":
		r.state.CurrentTime = controlTime(msg, effective)
		r.state.IsPlaying = false
	case "seek":
		r.state.CurrentTime = max(0, controlTime(msg, effective))
	case "restart":
		r.state.CurrentTime = 0
	case "changeVideo":
		if _, err := r.server.videoPath(msg.VideoID); err != nil {
			r.state.Error = err.Error()
			r.mu.Unlock()
			r.broadcastState()
			return
		}
		r.state.VideoID = msg.VideoID
		r.state.CurrentTime = 0
	default:
		r.mu.Unlock()
		c.sendJSON(map[string]any{"type": "error", "message": "unknown action"})
		return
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

func (r *RoomSession) startStream(path string, offset float64, includeAudio bool) error {
	r.videoRTP.Reset()
	r.audioRTP.Reset()
	return r.streamer.Start(path, offset, includeAudio)
}

func (r *RoomSession) stopPreview(version int64) {
	go func() {
		time.Sleep(900 * time.Millisecond)
		r.mu.Lock()
		pausedAtSameVersion := !r.state.IsPlaying && r.state.Version == version
		r.mu.Unlock()
		if pausedAtSameVersion {
			r.streamer.Stop()
		}
	}()
}

func (r *RoomSession) setupPeer(c *Client, sdp string) error {
	if strings.TrimSpace(sdp) == "" {
		return errors.New("empty offer")
	}

	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{ICEServers: r.server.iceServers()})
	if err != nil {
		return err
	}

	video, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
		MimeType:  webrtc.MimeTypeVP8,
		ClockRate: 90000,
	}, "video", "app-video")
	if err != nil {
		_ = pc.Close()
		return err
	}
	audio, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
		MimeType:  webrtc.MimeTypeOpus,
		ClockRate: 48000,
		Channels:  2,
	}, "audio", "app-video")
	if err != nil {
		_ = pc.Close()
		return err
	}

	if sender, err := pc.AddTrack(video); err == nil {
		go drainRTCP(sender)
	} else {
		_ = pc.Close()
		return err
	}
	if sender, err := pc.AddTrack(audio); err == nil {
		go drainRTCP(sender)
	} else {
		_ = pc.Close()
		return err
	}

	pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		if state == webrtc.ICEConnectionStateFailed ||
			state == webrtc.ICEConnectionStateClosed ||
			state == webrtc.ICEConnectionStateDisconnected {
			r.removePeer(c.id)
		}
	})

	offer := webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}
	if err := pc.SetRemoteDescription(offer); err != nil {
		_ = pc.Close()
		return err
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		_ = pc.Close()
		return err
	}
	gatherDone := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		_ = pc.Close()
		return err
	}
	<-gatherDone

	r.mu.Lock()
	if old := r.peers[c.id]; old != nil {
		_ = old.pc.Close()
	}
	r.peers[c.id] = &Peer{pc: pc, video: video, audio: audio}
	r.mu.Unlock()

	c.sendJSON(map[string]any{
		"type": "webrtc-answer",
		"sdp":  pc.LocalDescription().SDP,
	})
	return nil
}

func (r *RoomSession) removePeer(id string) {
	r.mu.Lock()
	peer := r.peers[id]
	delete(r.peers, id)
	r.mu.Unlock()
	if peer != nil {
		_ = peer.pc.Close()
	}
}

func (r *RoomSession) writeRTP(kind media.Kind, packet *rtp.Packet) {
	if kind == media.KindAudio {
		packet = r.audioRTP.Rewrite(packet)
	} else {
		packet = r.videoRTP.Rewrite(packet)
	}

	r.mu.Lock()
	peers := make(map[string]*Peer, len(r.peers))
	for id, peer := range r.peers {
		peers[id] = peer
	}
	r.mu.Unlock()

	for id, peer := range peers {
		clone := *packet
		clone.Payload = append([]byte(nil), packet.Payload...)
		var err error
		if kind == media.KindAudio {
			err = peer.audio.WriteRTP(&clone)
		} else {
			err = peer.video.WriteRTP(&clone)
		}
		if err != nil {
			r.removePeer(id)
		}
	}
}

func (r *RoomSession) streamError(err error) {
	r.setError(err)
}

func (r *RoomSession) setError(err error) {
	r.mu.Lock()
	r.state.Error = err.Error()
	r.state.Version++
	r.state.LastEvent = "stream-error"
	snapshot := r.state.Snapshot(time.Now())
	r.mu.Unlock()
	r.broadcast(map[string]any{"type": "state", "state": snapshot})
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
	r.mu.Lock()
	clients := make([]*Client, 0, len(r.clients))
	for _, client := range r.clients {
		clients = append(clients, client)
	}
	r.mu.Unlock()
	for _, client := range clients {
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

func (s *Server) getRoom(id string) *RoomSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rooms[id]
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
			Duration: s.probeDuration(path),
		})
	}
	return videos, nil
}

func (s *Server) probeDuration(path string) float64 {
	ffprobe := s.ffprobePath()
	out, err := exec.Command(ffprobe, "-v", "error", "-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		return 0
	}
	duration, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0
	}
	return duration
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

func (s *Server) shareURL(r *http.Request, roomID string) string {
	if s.cfg.PublicHost != "" {
		return s.publicShareURL(roomID)
	}
	if host := s.detectPublicHost(); host != "" {
		return withScheme(host) + "/r/" + roomID
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s/r/%s", scheme, r.Host, roomID)
}

func (s *Server) publicShareURL(roomID string) string {
	host := s.cfg.PublicHost
	if host == "" {
		host = s.detectPublicHost()
	}
	if host == "" {
		host = "localhost:" + s.cfg.Port
	}
	return withScheme(host) + "/r/" + roomID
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

func (s *Server) iceServers() []webrtc.ICEServer {
	servers := []webrtc.ICEServer{}
	if s.cfg.STUNURL != "" {
		servers = append(servers, webrtc.ICEServer{URLs: []string{s.cfg.STUNURL}})
	}
	if s.cfg.TURNURL != "" {
		servers = append(servers, webrtc.ICEServer{
			URLs:       []string{s.cfg.TURNURL},
			Username:   s.cfg.TURNUsername,
			Credential: s.cfg.TURNPassword,
		})
	}
	return servers
}

func (s *Server) iceServersForClient() []map[string]any {
	out := []map[string]any{}
	if s.cfg.STUNURL != "" {
		out = append(out, map[string]any{"urls": s.cfg.STUNURL})
	}
	if s.cfg.TURNURL != "" {
		out = append(out, map[string]any{
			"urls":       s.cfg.TURNURL,
			"username":   s.cfg.TURNUsername,
			"credential": s.cfg.TURNPassword,
		})
	}
	return out
}

func drainRTCP(sender *webrtc.RTPSender) {
	buf := make([]byte, 1500)
	for {
		if _, _, err := sender.Read(buf); err != nil {
			return
		}
	}
}

func allowedVideo(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".mkv", ".mov", ".webm", ".avi", ".m4v":
		return true
	default:
		return false
	}
}

func previewSecond(raw string) int {
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0
	}
	return int(math.Floor(seconds))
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

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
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

func randomID() string {
	var b [9]byte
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

func controlTime(msg wsIn, fallback float64) float64 {
	if msg.Time != nil {
		return *msg.Time
	}
	return fallback
}

func urlPathUnescape(value string) (string, error) {
	return url.PathUnescape(value)
}
