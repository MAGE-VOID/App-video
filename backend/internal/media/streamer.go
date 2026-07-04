package media

import (
	"context"
	"fmt"
	"io"
	"net"
	"os/exec"
	"sync"

	"github.com/pion/rtp"
)

type Kind string

const (
	KindVideo Kind = "video"
	KindAudio Kind = "audio"
)

type PacketHandler func(Kind, *rtp.Packet)
type ErrorHandler func(error)

type Streamer struct {
	ffmpegPath string
	onPacket   PacketHandler
	onError    ErrorHandler

	mu     sync.Mutex
	cancel context.CancelFunc
	conns  []*net.UDPConn
}

func NewStreamer(ffmpegPath string, onPacket PacketHandler, onError ErrorHandler) *Streamer {
	return &Streamer{ffmpegPath: ffmpegPath, onPacket: onPacket, onError: onError}
}

func (s *Streamer) Start(input string, offset float64, includeAudio bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.stopLocked()

	ctx, cancel := context.WithCancel(context.Background())
	videoConn, videoPort, err := listenUDP()
	if err != nil {
		cancel()
		return err
	}
	audioConn, audioPort, err := listenUDP()
	if err != nil {
		_ = videoConn.Close()
		cancel()
		return err
	}

	s.cancel = cancel
	s.conns = []*net.UDPConn{videoConn, audioConn}
	go s.readRTP(ctx, KindVideo, videoConn)
	go s.readRTP(ctx, KindAudio, audioConn)

	videoArgs := []string{
		"-hide_banner", "-loglevel", "warning",
		"-re", "-ss", fmt.Sprintf("%.3f", offset), "-i", input, "-map", "0:v:0",
		"-an", "-c:v", "libvpx", "-deadline", "realtime", "-cpu-used", "4",
		"-b:v", "2500k", "-maxrate", "4000k", "-bufsize", "8000k", "-g", "60",
		"-f", "rtp", fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", videoPort),
	}
	audioArgs := []string{
		"-hide_banner", "-loglevel", "warning",
		"-re", "-ss", fmt.Sprintf("%.3f", offset), "-i", input, "-map", "0:a:0?",
		"-vn", "-ac", "2", "-ar", "48000", "-c:a", "libopus", "-b:a", "128k", "-application", "audio",
		"-f", "rtp", fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", audioPort),
	}

	if _, err := s.startFFmpeg(ctx, "video", videoArgs, true); err != nil {
		s.stopLocked()
		return err
	}

	if includeAudio {
		// ponytail: audio is best-effort so videos without audio still play.
		_, _ = s.startFFmpeg(ctx, "audio", audioArgs, false)
	}

	return nil
}

func (s *Streamer) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
}

func (s *Streamer) stopLocked() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	for _, conn := range s.conns {
		_ = conn.Close()
	}
	s.conns = nil
}

func (s *Streamer) startFFmpeg(ctx context.Context, name string, args []string, reportExit bool) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, s.ffmpegPath, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start ffmpeg %s: %w", name, err)
	}
	go func() {
		if err := cmd.Wait(); err != nil && reportExit && ctx.Err() == nil && s.onError != nil {
			s.onError(fmt.Errorf("ffmpeg %s stopped: %w", name, err))
		}
	}()
	return cmd, nil
}

func (s *Streamer) readRTP(ctx context.Context, kind Kind, conn *net.UDPConn) {
	buf := make([]byte, 1600)
	for {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() == nil && s.onError != nil {
				s.onError(fmt.Errorf("read %s rtp: %w", kind, err))
			}
			return
		}
		var packet rtp.Packet
		if err := packet.Unmarshal(buf[:n]); err != nil {
			continue
		}
		if s.onPacket != nil {
			s.onPacket(kind, &packet)
		}
	}
}

func listenUDP() (*net.UDPConn, int, error) {
	addr, err := net.ResolveUDPAddr("udp4", "127.0.0.1:0")
	if err != nil {
		return nil, 0, err
	}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return nil, 0, err
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	return conn, port, nil
}
