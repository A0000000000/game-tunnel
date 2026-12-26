package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"
)

const (
	maxBroadcastLength  = 512
	maxBroadcastHistory = 256
)

type broadcastMessage struct {
	id   uint64
	text string
}

type broadcastRequest struct {
	Message string `json:"message"`
}

type broadcastResponse struct {
	OK bool   `json:"ok"`
	ID uint64 `json:"id"`
}

// publishBroadcast queues a message for every heartbeat connection that stays
// open at the time of this call. Heartbeat connections opened later start at
// the current broadcast ID and do not receive old messages.
func (s *Server) publishBroadcast(text string) (uint64, error) {
	if text == "" || len(text) > maxBroadcastLength {
		return 0, errors.New("广播消息长度必须为 1..512 字节")
	}
	if !validBroadcastText(text) {
		return 0, errors.New("广播消息包含不允许的控制字符")
	}
	s.broadcastMu.Lock()
	defer s.broadcastMu.Unlock()
	s.broadcastSeq++
	s.broadcasts = append(s.broadcasts, broadcastMessage{id: s.broadcastSeq, text: text})
	if len(s.broadcasts) > maxBroadcastHistory {
		s.broadcasts = append([]broadcastMessage(nil), s.broadcasts[len(s.broadcasts)-maxBroadcastHistory:]...)
	}
	return s.broadcastSeq, nil
}

func validBroadcastText(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if r == '\n' || r == '\r' || r == '\t' {
			continue
		}
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func (s *Server) latestBroadcastID() uint64 {
	s.broadcastMu.Lock()
	defer s.broadcastMu.Unlock()
	return s.broadcastSeq
}

func (s *Server) nextBroadcastAfter(cursor uint64) (uint64, string, bool) {
	s.broadcastMu.Lock()
	defer s.broadcastMu.Unlock()
	for _, message := range s.broadcasts {
		if message.id > cursor {
			return message.id, message.text, true
		}
	}
	return 0, "", false
}

func (s *Server) handleBroadcast(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var request broadcastRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "请求必须是 JSON 且包含 message 字段", http.StatusBadRequest)
		return
	}
	message := strings.TrimSpace(request.Message)
	id, err := s.publishBroadcast(message)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.logger.Printf("broadcast #%d queued: %q", id, message)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if err := json.NewEncoder(w).Encode(broadcastResponse{OK: true, ID: id}); err != nil {
		s.logger.Printf("write broadcast response: %v", err)
	}
}
