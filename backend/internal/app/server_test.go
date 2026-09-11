package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"app-video/backend/internal/room"
)

func TestControlPlayPauseSeek(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(*RoomSession)
		msg       wsIn
		wantTime  float64
		wantPlay  bool
		wantEvent string
	}{
		{
			name: "play",
			msg: wsIn{
				Type:   "control",
				Action: "play",
				Time:   floatPtr(42.5),
			},
			wantTime:  42.5,
			wantPlay:  true,
			wantEvent: "play",
		},
		{
			name: "pause",
			setup: func(r *RoomSession) {
				r.state.IsPlaying = true
			},
			msg: wsIn{
				Type:   "control",
				Action: "pause",
				Time:   floatPtr(15),
			},
			wantTime:  15,
			wantPlay:  false,
			wantEvent: "pause",
		},
		{
			name: "seek clamps negative time",
			msg: wsIn{
				Type:   "control",
				Action: "seek",
				Time:   floatPtr(-3),
			},
			wantTime:  0,
			wantPlay:  false,
			wantEvent: "seek",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, c := newControlFixture(t)
			if tt.setup != nil {
				tt.setup(r)
			}

			r.control(c, tt.msg)

			if r.state.CurrentTime != tt.wantTime {
				t.Fatalf("current time mismatch: got %v want %v", r.state.CurrentTime, tt.wantTime)
			}
			if r.state.IsPlaying != tt.wantPlay {
				t.Fatalf("play state mismatch: got %v want %v", r.state.IsPlaying, tt.wantPlay)
			}
			if r.state.Version != 8 {
				t.Fatalf("version mismatch: got %v want 8", r.state.Version)
			}
			if r.state.LastEvent != tt.wantEvent {
				t.Fatalf("last event mismatch: got %q want %q", r.state.LastEvent, tt.wantEvent)
			}
			if len(r.events) != 1 || r.events[0].Action != tt.wantEvent {
				t.Fatalf("event not recorded correctly: %#v", r.events)
			}
		})
	}
}

func TestControlRejectsInvalidActionWithoutMutatingState(t *testing.T) {
	r, c := newControlFixture(t)
	before := r.state

	r.control(c, wsIn{Type: "control", Action: "bogus", Time: floatPtr(99)})

	if r.state != before {
		t.Fatalf("state mutated on invalid action: got %#v want %#v", r.state, before)
	}
	if len(r.events) != 0 {
		t.Fatalf("unexpected event recorded: %#v", r.events)
	}
	assertErrorQueued(t, c)
}

func TestControlRejectsFailedChangeVideoWithoutMutatingState(t *testing.T) {
	r, c := newControlFixture(t)
	before := r.state

	r.control(c, wsIn{Type: "control", Action: "changeVideo", VideoID: "missing.mp4"})

	if r.state != before {
		t.Fatalf("state mutated on failed changeVideo: got %#v want %#v", r.state, before)
	}
	if len(r.events) != 0 {
		t.Fatalf("unexpected event recorded: %#v", r.events)
	}
	assertErrorQueued(t, c)
}

func TestCriticalBroadcastRemovesSlowClient(t *testing.T) {
	r, _ := newControlFixture(t)
	slow := &Client{id: "slow", name: "Slow", send: make(chan any), room: r}
	r.clients[slow.id] = slow

	r.broadcast(map[string]any{"type": "state", "state": room.Snapshot{}})

	if _, ok := r.clients[slow.id]; ok {
		t.Fatal("slow client was not removed after failed critical enqueue")
	}
}

func TestChatBroadcastRemainsBestEffort(t *testing.T) {
	r, _ := newControlFixture(t)
	slow := &Client{id: "slow", name: "Slow", send: make(chan any), room: r}
	r.clients[slow.id] = slow

	r.broadcast(map[string]any{"type": "chat", "message": ChatMessage{Text: "hello"}})

	if _, ok := r.clients[slow.id]; !ok {
		t.Fatal("slow client was removed for best-effort chat")
	}
}

func TestVideoPathRejectsUnsafeAndUnsupportedNames(t *testing.T) {
	r, _ := newControlFixture(t)
	s := r.server

	if _, err := s.videoPath("../one.mp4"); err == nil {
		t.Fatal("expected path traversal to be rejected")
	}
	if _, err := s.videoPath("movie.avi"); err == nil {
		t.Fatal("expected unsupported avi to be rejected")
	}
	if _, err := s.videoPath("one.mp4"); err != nil {
		t.Fatalf("expected browser-safe video to be accepted: %v", err)
	}
	if _, err := s.videoPath("movie.mkv"); err != nil {
		t.Fatalf("expected mkv to be accepted for ffmpeg conversion: %v", err)
	}
}

func TestMediaRequiresRoom(t *testing.T) {
	r, _ := newControlFixture(t)
	req := httptest.NewRequest(http.MethodGet, "/media/one.mp4", nil)
	rec := httptest.NewRecorder()

	if r.server.authorizeMediaRequest(rec, req, "one.mp4") {
		t.Fatal("expected media without room to be rejected")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
}

func TestMediaAcceptsValidRoom(t *testing.T) {
	r, _ := newControlFixture(t)
	r.server.rooms[r.state.RoomID] = r
	req := httptest.NewRequest(http.MethodGet, "/media/one.mp4?room=room1", nil)
	rec := httptest.NewRecorder()

	if !r.server.authorizeMediaRequest(rec, req, "one.mp4") {
		t.Fatalf("expected valid room to authorize media, status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestRandomRoomIDHasFiveCharacters(t *testing.T) {
	for range 100 {
		if id := randomRoomID(); len(id) != 5 {
			t.Fatalf("room id %q has length %d, want 5", id, len(id))
		}
	}
}

func TestAllowOriginDefaultsForLANDevelopment(t *testing.T) {
	s := NewServer(Config{})

	allowed := []struct {
		origin      string
		requestHost string
	}{
		{"http://localhost:5173", "localhost:8080"},
		{"http://127.0.0.1:5173", "localhost:8080"},
		{"http://192.168.1.50:5173", "localhost:8080"},
		{"http://10.0.0.25:5173", "localhost:8080"},
		{"http://100.110.134.102:5173", "localhost:8080"},
		{"http://app.local:5173", "localhost:8080"},
		{"http://example.test:8080", "example.test:8080"},
	}
	for _, tt := range allowed {
		if !s.allowOrigin(tt.origin, tt.requestHost) {
			t.Fatalf("origin %q with request host %q was rejected", tt.origin, tt.requestHost)
		}
	}
}

func TestAllowOriginRejectsUnknownPublicOriginByDefault(t *testing.T) {
	s := NewServer(Config{})

	if s.allowOrigin("https://evil.example", "localhost:8080") {
		t.Fatal("expected unknown public origin to be rejected")
	}
}

func TestAllowOriginHonorsExplicitList(t *testing.T) {
	s := NewServer(Config{AllowedOrigins: "http://allowed.example:5173"})

	if !s.allowOrigin("http://allowed.example:5173", "localhost:8080") {
		t.Fatal("expected configured origin to be accepted")
	}
	if s.allowOrigin("http://192.168.1.50:5173", "localhost:8080") {
		t.Fatal("expected LAN origin to be rejected when ALLOWED_ORIGINS is explicit")
	}
}

func TestMediaStart(t *testing.T) {
	tests := []struct {
		raw  string
		want float64
	}{
		{raw: "", want: 0},
		{raw: "3600.5", want: 3600.5},
		{raw: "-1", want: 0},
		{raw: "NaN", want: 0},
		{raw: "+Inf", want: 0},
		{raw: "invalid", want: 0},
	}

	for _, test := range tests {
		if got := mediaStart(test.raw); got != test.want {
			t.Errorf("mediaStart(%q) = %v, want %v", test.raw, got, test.want)
		}
	}
}

func TestAllowOriginAllowsConfiguredPublicHostAcrossDevPort(t *testing.T) {
	s := NewServer(Config{PublicHost: "190.233.31.68:8080"})

	if !s.allowOrigin("http://190.233.31.68:5173", "localhost:8080") {
		t.Fatal("expected configured public host to be accepted from Vite dev port")
	}
}

func TestShareURLPrefersBrowserOrigin(t *testing.T) {
	s := NewServer(Config{})
	req := httptest.NewRequest(http.MethodPost, "http://localhost:8080/api/rooms", nil)
	req.Header.Set("Origin", "http://100.110.134.102:8080")

	got := s.shareURL(req, "a7K2p")
	want := "http://100.110.134.102:8080/r/a7K2p"
	if got != want {
		t.Fatalf("share url = %q, want %q", got, want)
	}
}

func TestShareURLPublicHostOverridesBrowserOrigin(t *testing.T) {
	s := NewServer(Config{PublicHost: "https://watch.example"})
	req := httptest.NewRequest(http.MethodPost, "http://localhost:8080/api/rooms", nil)
	req.Header.Set("Origin", "http://100.110.134.102:5173")

	got := s.shareURL(req, "a7K2p")
	want := "https://watch.example/r/a7K2p"
	if got != want {
		t.Fatalf("share url = %q, want %q", got, want)
	}
}

func TestShareURLFallsBackToRequestHostWithoutOrigin(t *testing.T) {
	s := NewServer(Config{})
	req := httptest.NewRequest(http.MethodPost, "http://localhost:8080/api/rooms", nil)

	got := s.shareURL(req, "a7K2p")
	want := "http://localhost:8080/r/a7K2p"
	if got != want {
		t.Fatalf("share url = %q, want %q", got, want)
	}
}

func newControlFixture(t *testing.T) (*RoomSession, *Client) {
	t.Helper()

	videoDir := t.TempDir()
	for _, name := range []string{"one.mp4", "two.webm", "movie.mkv"} {
		if err := os.WriteFile(filepath.Join(videoDir, name), []byte("video"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	s := NewServer(Config{
		PublicHost: "http://example.test",
		VideoDir:   videoDir,
		RoomTTL:    time.Hour,
	})
	r := &RoomSession{
		state: room.State{
			RoomID:      "room1",
			VideoID:     "one.mp4",
			CurrentTime: 12,
			UpdatedAt:   time.Unix(100, 0),
			Version:     7,
			LastEvent:   "initial",
		},
		clients: map[string]*Client{},
		events:  []RoomEvent{},
		server:  s,
	}
	c := &Client{
		id:   "client1",
		name: "Alice",
		send: make(chan any, 8),
		room: r,
	}
	return r, c
}

func assertErrorQueued(t *testing.T, c *Client) {
	t.Helper()

	select {
	case msg := <-c.send:
		payload, ok := msg.(map[string]any)
		if !ok {
			t.Fatalf("error payload has type %T", msg)
		}
		if payload["type"] != "error" {
			t.Fatalf("queued message type = %v, want error", payload["type"])
		}
	default:
		t.Fatal("expected an error message")
	}
}

func floatPtr(value float64) *float64 {
	return &value
}
