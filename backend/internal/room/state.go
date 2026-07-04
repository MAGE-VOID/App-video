package room

import "time"

type State struct {
	RoomID      string
	VideoID     string
	IsPlaying   bool
	CurrentTime float64
	UpdatedAt   time.Time
	UpdatedBy   string
	Version     int64
	LastEvent   string
	Error       string
}

type Snapshot struct {
	RoomID      string  `json:"roomId"`
	VideoID     string  `json:"videoId"`
	IsPlaying   bool    `json:"isPlaying"`
	CurrentTime float64 `json:"currentTime"`
	UpdatedAt   int64   `json:"updatedAt"`
	UpdatedBy   string  `json:"updatedBy"`
	Version     int64   `json:"version"`
	LastEvent   string  `json:"lastEvent"`
	Error       string  `json:"error,omitempty"`
	ServerTime  int64   `json:"serverTime"`
}

func (s State) EffectiveTime(now time.Time) float64 {
	if !s.IsPlaying || s.UpdatedAt.IsZero() {
		return s.CurrentTime
	}
	elapsed := now.Sub(s.UpdatedAt).Seconds()
	if elapsed < 0 {
		return s.CurrentTime
	}
	return s.CurrentTime + elapsed
}

func (s State) Snapshot(now time.Time) Snapshot {
	return Snapshot{
		RoomID:      s.RoomID,
		VideoID:     s.VideoID,
		IsPlaying:   s.IsPlaying,
		CurrentTime: s.CurrentTime,
		UpdatedAt:   s.UpdatedAt.UnixMilli(),
		UpdatedBy:   s.UpdatedBy,
		Version:     s.Version,
		LastEvent:   s.LastEvent,
		Error:       s.Error,
		ServerTime:  now.UnixMilli(),
	}
}
