package codex

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestULawRoundtripAndResample(t *testing.T) {
	// 20ms at 16 kHz = 320 samples (640 bytes)
	pcm16k := make([]byte, 640)
	for i := 0; i < 320; i++ {
		v := int16(4000)
		if i%20 >= 10 {
			v = -4000
		}
		binary.LittleEndian.PutUint16(pcm16k[i*2:i*2+2], uint16(v))
	}
	ulaw := encodePCM16kToPCMU8k(pcm16k)
	if len(ulaw) != 160 {
		t.Fatalf("expected 160 ulaw bytes, got %d", len(ulaw))
	}
	pcm24k, _ := decodePCMU8kToPCM24k(ulaw, 0)
	if len(pcm24k) != 160*3*2 {
		t.Fatalf("expected 960 bytes of 24kHz PCM, got %d", len(pcm24k))
	}
}

func TestClassifyCodexVoiceError(t *testing.T) {
	cases := []struct {
		err  string
		want string
	}{
		{"codex: Method not found (code -32601)", "update_codex"},
		{"realtime conversation requires API key auth", "auth"},
		{`{"error":{"message":"Unauthorized access","code":"unauthorized"}}`, "auth"},
		{"context deadline exceeded (timeout)", "network"},
	}
	for _, tc := range cases {
		code, msg := classifyCodexVoiceError(errors.New(tc.err))
		if code != tc.want || msg == "" {
			t.Errorf("classify(%q) = (%q, %q), want code %q", tc.err, code, msg, tc.want)
		}
	}
}

func TestLiveCodexVoiceWS(t *testing.T) {
	if os.Getenv("CODEX_LIVE_VOICE_TEST") != "1" {
		t.Skip("set CODEX_LIVE_VOICE_TEST=1 to run live Codex voice call test")
	}
	home, _ := os.UserHomeDir()
	m := NewManager(home, os.TempDir(), "")
	defer m.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Start an ephemeral thread
	p, _ := json.Marshal(map[string]interface{}{"cwd": os.TempDir(), "ephemeral": true})
	raw, err := m.Call(ctx, "thread/start", p)
	if err != nil {
		t.Fatalf("thread/start failed: %v", err)
	}
	var startRes struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(raw, &startRes); err != nil || startRes.Thread.ID == "" {
		t.Fatalf("bad thread/start response: %s", string(raw))
	}
	tid := startRes.Thread.ID
	t.Logf("started ephemeral thread %s", tid)

	srv := httptest.NewServer(m)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/codex/voice/ws?threadId=" + tid
	ws, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer ws.Close()

	gotListening := false
	gotAudioBytes := 0
	gotTranscript := ""
	sentPrompt := false

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		mt, data, err := ws.ReadMessage()
		if err != nil {
			t.Fatalf("ws read error: %v", err)
		}
		if mt == websocket.BinaryMessage {
			gotAudioBytes += len(data)
			if gotTranscript != "" && gotAudioBytes > 4800 {
				break
			}
			continue
		}
		var ev map[string]interface{}
		_ = json.Unmarshal(data, &ev)
		t.Logf("ws event: %s", string(data))
		switch ev["type"] {
		case "error":
			t.Fatalf("voice error: %v", ev["message"])
		case "status":
			if ev["state"] == "listening" && !sentPrompt {
				gotListening = true
				sentPrompt = true
				_ = ws.WriteJSON(map[string]string{
					"type": "text",
					"text": "Say hello in three words.",
				})
			}
		case "transcript":
			if txt, _ := ev["text"].(string); txt != "" {
				if ev["final"] == true {
					gotTranscript = txt
				} else {
					gotTranscript += txt
				}
			}
		}
		if gotTranscript != "" && gotAudioBytes > 4800 {
			break
		}
	}

	_ = ws.WriteJSON(map[string]string{"type": "stop"})

	if !gotListening {
		t.Fatalf("never reached listening state")
	}
	if gotAudioBytes == 0 {
		t.Fatalf("received 0 bytes of 24kHz PCM audio")
	}
	if gotTranscript == "" {
		t.Fatalf("received empty transcript")
	}
	t.Logf("SUCCESS: received %d bytes of 24kHz PCM audio, transcript=%q", gotAudioBytes, gotTranscript)
}
