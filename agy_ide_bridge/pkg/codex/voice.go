package codex

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/wlynxg/anet"
)

type realtimeEvent struct {
	method string
	params json.RawMessage
}

func (m *Manager) subscribeRealtime(threadID string) (chan realtimeEvent, func()) {
	ch := make(chan realtimeEvent, 256)
	m.realtimeMu.Lock()
	if m.realtimeSubs == nil {
		m.realtimeSubs = make(map[string]map[chan realtimeEvent]struct{})
	}
	if m.realtimeSubs[threadID] == nil {
		m.realtimeSubs[threadID] = make(map[chan realtimeEvent]struct{})
	}
	m.realtimeSubs[threadID][ch] = struct{}{}
	m.realtimeMu.Unlock()
	return ch, func() {
		m.realtimeMu.Lock()
		if set := m.realtimeSubs[threadID]; set != nil {
			delete(set, ch)
			if len(set) == 0 {
				delete(m.realtimeSubs, threadID)
			}
		}
		m.realtimeMu.Unlock()
	}
}

func (m *Manager) dispatchRealtime(threadID, method string, params json.RawMessage) {
	if threadID == "" {
		return
	}
	m.realtimeMu.Lock()
	set := m.realtimeSubs[threadID]
	if len(set) == 0 {
		m.realtimeMu.Unlock()
		return
	}
	ev := realtimeEvent{method: method, params: append(json.RawMessage(nil), params...)}
	for ch := range set {
		select {
		case ch <- ev:
		default:
		}
	}
	m.realtimeMu.Unlock()
}

// handleVoiceSettings serves GET/POST /api/codex/voice/settings (wraps account/voiceSettings/read & write).
func (m *Manager) handleVoiceSettings(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	switch r.Method {
	case http.MethodGet:
		raw, err := m.Call(ctx, "account/voiceSettings/read", json.RawMessage(`{}`))
		if err != nil {
			code, msg := classifyCodexVoiceError(err)
			writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "code": code, "error": msg})
			return
		}
		var parsed map[string]interface{}
		if json.Unmarshal(raw, &parsed) != nil {
			parsed = map[string]interface{}{}
		}
		parsed["success"] = true
		writeJSON(w, http.StatusOK, parsed)
	case http.MethodPost:
		var body struct {
			Voice string `json:"voice"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil || strings.TrimSpace(body.Voice) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]interface{}{"success": false, "error": "expected {\"voice\"}"})
			return
		}
		p, _ := json.Marshal(map[string]string{"voice": strings.TrimSpace(body.Voice)})
		raw, err := m.Call(ctx, "account/voiceSettings/write", p)
		if err != nil {
			code, msg := classifyCodexVoiceError(err)
			writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "code": code, "error": msg})
			return
		}
		var parsed map[string]interface{}
		if json.Unmarshal(raw, &parsed) != nil {
			parsed = map[string]interface{}{}
		}
		parsed["success"] = true
		writeJSON(w, http.StatusOK, parsed)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]interface{}{"success": false, "error": "method not allowed"})
	}
}

// serveVoiceWS bridges a live two-way Codex realtime voice call over a single WebSocket:
//
//   - Binary frames in  (client → bridge): 16 kHz, 16-bit signed LE mono PCM microphone audio
//   - Binary frames out (bridge → client): 24 kHz, 16-bit signed LE mono PCM speaker audio
//   - Text JSON frames  (both ways): status, live transcripts, barge-in interrupt, mute, stop, errors
//
// For ChatGPT OAuth accounts, Codex app-server requires WebRTC (version "v3", transport "webrtc");
// the bridge terminates WebRTC locally via pure-Go pion/webrtc (PCMU/8000) so Android and VS Code
// clients need no WebRTC stack and reuse their existing PCM audio engines. For API-key accounts,
// the bridge uses app-server's native WebSocket audio transport (appendAudio / outputAudio/delta).
func (m *Manager) serveVoiceWS(w http.ResponseWriter, r *http.Request) {
	threadID := strings.TrimSpace(r.URL.Query().Get("threadId"))
	voiceName := strings.TrimSpace(r.URL.Query().Get("voice"))

	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	_ = ws.UnderlyingConn().SetDeadline(time.Time{})
	defer ws.Close()

	var writeMu sync.Mutex
	closed := int32(0)
	sendJSON := func(v interface{}) {
		if atomic.LoadInt32(&closed) != 0 {
			return
		}
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_ = ws.WriteMessage(websocket.TextMessage, b)
	}
	sendAudio := func(pcm24k []byte) {
		if atomic.LoadInt32(&closed) != 0 || len(pcm24k) == 0 {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = ws.WriteMessage(websocket.BinaryMessage, pcm24k)
	}
	fail := func(code, msg string) {
		sendJSON(map[string]interface{}{
			"type":    "error",
			"code":    code,
			"message": msg,
			"fatal":   true,
		})
		sendJSON(map[string]interface{}{
			"type":    "status",
			"state":   "failed",
			"message": msg,
		})
	}

	if threadID == "" {
		fail("other", "Missing Codex threadId for voice call.")
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer func() {
		atomic.StoreInt32(&closed, 1)
		cancel()
	}()

	var muted int32
	var liveReady int32
	var useWebSocketTransport int32
	var pc *webrtc.PeerConnection
	var ulawBufMu sync.Mutex
	var ulawQueue []byte
	var startedOnce sync.Once
	markListening := func() {
		startedOnce.Do(func() {
			atomic.StoreInt32(&liveReady, 1)
			sendJSON(map[string]interface{}{
				"type":    "status",
				"state":   "listening",
				"message": "Listening",
			})
		})
	}

	// Start reading from the client WebSocket IMMEDIATELY after upgrade so gorilla/websocket
	// answers client Ping frames with Pong during the 3-5s Codex/WebRTC startup handshake
	// (Android's bridge OkHttp wsClient uses a tight 1s ping interval) and so client disconnect
	// or {"type":"stop"} cancels startup right away.
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		defer cancel()
		for {
			mt, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if ctx.Err() != nil {
				return
			}
			switch mt {
			case websocket.BinaryMessage:
				if atomic.LoadInt32(&liveReady) == 0 || atomic.LoadInt32(&muted) != 0 || len(data) < 2 {
					continue
				}
				if atomic.LoadInt32(&useWebSocketTransport) == 0 {
					ulaw := encodePCM16kToPCMU8k(data)
					ulawBufMu.Lock()
					// cap buffer to 400ms (3200 bytes) to prevent latency buildup
					if len(ulawQueue) > 3200 {
						ulawQueue = ulawQueue[len(ulawQueue)-1600:]
					}
					ulawQueue = append(ulawQueue, ulaw...)
					ulawBufMu.Unlock()
				} else {
					ap, _ := json.Marshal(map[string]interface{}{
						"threadId": threadID,
						"audio": map[string]interface{}{
							"data":              base64.StdEncoding.EncodeToString(data),
							"sampleRate":        16000,
							"numChannels":       1,
							"samplesPerChannel": len(data) / 2,
						},
					})
					go func() {
						actx, acancel := context.WithTimeout(ctx, 5*time.Second)
						defer acancel()
						_, _ = m.Call(actx, "thread/realtime/appendAudio", ap)
					}()
				}
			case websocket.TextMessage:
				var ctrl struct {
					Type  string `json:"type"`
					Muted bool   `json:"muted"`
					Text  string `json:"text"`
				}
				if json.Unmarshal(data, &ctrl) != nil {
					continue
				}
				switch ctrl.Type {
				case "stop":
					sendJSON(map[string]interface{}{"type": "status", "state": "stopping", "message": "Ending…"})
					return
				case "mute":
					if ctrl.Muted {
						atomic.StoreInt32(&muted, 1)
					} else {
						atomic.StoreInt32(&muted, 0)
					}
				case "text":
					if strings.TrimSpace(ctrl.Text) != "" && atomic.LoadInt32(&liveReady) != 0 {
						tp, _ := json.Marshal(map[string]interface{}{
							"threadId": threadID,
							"role":     "user",
							"text":     ctrl.Text,
						})
						go func() {
							tctx, tcancel := context.WithTimeout(ctx, 10*time.Second)
							defer tcancel()
							_, _ = m.Call(tctx, "thread/realtime/appendText", tp)
						}()
					}
				}
			}
		}
	}()

	sendJSON(map[string]interface{}{"type": "status", "state": "connecting", "message": "Starting Codex…"})

	if _, err := m.Ensure(ctx); err != nil {
		code, msg := classifyCodexVoiceError(err)
		fail(code, msg)
		return
	}

	// Optional voice selection (best-effort; do not block call startup if account doesn't support it)
	if voiceName != "" {
		vp, _ := json.Marshal(map[string]string{"voice": voiceName})
		vctx, vcancel := context.WithTimeout(ctx, 5*time.Second)
		_, _ = m.Call(vctx, "account/voiceSettings/write", vp)
		vcancel()
	}

	// Detect auth type: ChatGPT OAuth requires WebRTC v3; API key supports WebSocket PCM directly.
	{
		actx, acancel := context.WithTimeout(ctx, 8*time.Second)
		if raw, err := m.Call(actx, "account/read", json.RawMessage(`{}`)); err == nil {
			var acc struct {
				Account *struct {
					Type string `json:"type"`
				} `json:"account"`
			}
			if json.Unmarshal(raw, &acc) == nil && acc.Account != nil && strings.EqualFold(acc.Account.Type, "apiKey") {
				atomic.StoreInt32(&useWebSocketTransport, 1)
			}
		}
		acancel()
	}

	evCh, unsub := m.subscribeRealtime(threadID)
	defer unsub()

	stopRealtime := func() {
		sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer scancel()
		p, _ := json.Marshal(map[string]string{"threadId": threadID})
		_, _ = m.Call(sctx, "thread/realtime/stop", p)
	}

	if atomic.LoadInt32(&useWebSocketTransport) == 0 {
		// ---- WebRTC v3 mode (ChatGPT Plus/Pro/Team OAuth) ----
		sendJSON(map[string]interface{}{"type": "status", "state": "connecting", "message": "Connecting voice…"})

		me := &webrtc.MediaEngine{}
		if err := me.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypePCMU, ClockRate: 8000, Channels: 1},
			PayloadType:        0,
		}, webrtc.RTPCodecTypeAudio); err != nil {
			fail("other", "Failed to initialize voice codec: "+err.Error())
			return
		}
		se := webrtc.SettingEngine{}
		if wn := newWebRTCNet(); wn != nil {
			se.SetNet(wn)
		}
		api := webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithSettingEngine(se))
		var err error
		pc, err = api.NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			fail("network", "Failed to create voice connection: "+err.Error())
			return
		}
		defer pc.Close()

		audioTrack, err := webrtc.NewTrackLocalStaticSample(
			webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypePCMU, ClockRate: 8000, Channels: 1},
			"audio", "antigem-mic",
		)
		if err != nil {
			fail("other", "Failed to create microphone track: "+err.Error())
			return
		}
		if _, err := pc.AddTrack(audioTrack); err != nil {
			fail("other", "Failed to attach microphone track: "+err.Error())
			return
		}

		dc, err := pc.CreateDataChannel("oai-events", nil)
		if err != nil {
			fail("other", "Failed to open voice events channel: "+err.Error())
			return
		}
		dc.OnMessage(func(msg webrtc.DataChannelMessage) {
			var ev struct {
				Type string `json:"type"`
				Turn *struct {
					Role string `json:"role"`
				} `json:"turn"`
			}
			if json.Unmarshal(msg.Data, &ev) != nil {
				return
			}
			switch ev.Type {
			case "session.started":
				markListening()
			case "input_audio_buffer.speech_started":
				sendJSON(map[string]interface{}{"type": "interrupt"})
			case "turn.created":
				if ev.Turn != nil && ev.Turn.Role == "user" {
					sendJSON(map[string]interface{}{"type": "interrupt"})
				}
			}
		})

		iceConnected := make(chan struct{})
		iceFailed := make(chan string, 1)
		var iceConnOnce sync.Once
		pc.OnICEConnectionStateChange(func(s webrtc.ICEConnectionState) {
			switch s {
			case webrtc.ICEConnectionStateConnected, webrtc.ICEConnectionStateCompleted:
				iceConnOnce.Do(func() { close(iceConnected) })
			case webrtc.ICEConnectionStateFailed:
				select {
				case iceFailed <- "Voice media connection failed (UDP/TCP blocked or network changed).":
				default:
				}
			case webrtc.ICEConnectionStateDisconnected:
				// brief disconnects may recover; if ctx is still alive let ICE try
			}
		})

		pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			var prevSample int16
			buf := make([]byte, 2048)
			for {
				n, _, err := track.Read(buf)
				if err != nil {
					return
				}
				// Strip RTP header (12 bytes + CSRC + optional extension)
				payload := rtpPayload(buf[:n])
				if len(payload) == 0 {
					continue
				}
				pcm24k, last := decodePCMU8kToPCM24k(payload, prevSample)
				prevSample = last
				sendAudio(pcm24k)
			}
		})

		offer, err := pc.CreateOffer(nil)
		if err != nil {
			fail("network", "Failed to create voice offer: "+err.Error())
			return
		}
		gatherDone := webrtc.GatheringCompletePromise(pc)
		if err := pc.SetLocalDescription(offer); err != nil {
			fail("network", "Failed to set voice offer: "+err.Error())
			return
		}
		select {
		case <-gatherDone:
		case <-time.After(8 * time.Second):
		case <-ctx.Done():
			return
		}

		startParams, _ := json.Marshal(map[string]interface{}{
			"threadId":       threadID,
			"outputModality": "audio",
			"version":        "v3",
			"transport": map[string]interface{}{
				"type": "webrtc",
				"sdp":  pc.LocalDescription().SDP,
			},
		})
		sctx, scancel := context.WithTimeout(ctx, 20*time.Second)
		_, err = m.Call(sctx, "thread/realtime/start", startParams)
		scancel()
		if err != nil {
			code, msg := classifyCodexVoiceError(err)
			fail(code, msg)
			return
		}
		defer stopRealtime()

		// Wait for SDP answer or early error
		sdpTimer := time.NewTimer(15 * time.Second)
		defer sdpTimer.Stop()
		gotSDP := false
		for !gotSDP {
			select {
			case ev := <-evCh:
				switch ev.method {
				case "thread/realtime/sdp":
					var p struct {
						SDP string `json:"sdp"`
					}
					if json.Unmarshal(ev.params, &p) == nil && p.SDP != "" {
						if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: p.SDP}); err != nil {
							fail("network", "Invalid voice answer from Codex: "+err.Error())
							return
						}
						gotSDP = true
					}
				case "thread/realtime/error":
					var p struct {
						Message string `json:"message"`
					}
					_ = json.Unmarshal(ev.params, &p)
					code, msg := classifyCodexVoiceError(errors.New(p.Message))
					fail(code, msg)
					return
				case "thread/realtime/closed":
					var p struct {
						Reason string `json:"reason"`
					}
					_ = json.Unmarshal(ev.params, &p)
					msg := "Codex closed the voice session."
					if p.Reason != "" && p.Reason != "requested" {
						msg = "Codex closed the voice session: " + p.Reason
					}
					fail("other", msg)
					return
				}
			case <-sdpTimer.C:
				fail("network", "Timed out waiting for Codex voice handshake.")
				return
			case <-ctx.Done():
				return
			}
		}

		// Pace 20ms (160-byte) PCMU frames to the WebRTC track; send u-law silence when muted or queue empty
		go func() {
			tk := time.NewTicker(20 * time.Millisecond)
			defer tk.Stop()
			frame := make([]byte, 160)
			for {
				select {
				case <-ctx.Done():
					return
				case <-tk.C:
					if atomic.LoadInt32(&muted) != 0 {
						ulawBufMu.Lock()
						ulawQueue = ulawQueue[:0]
						ulawBufMu.Unlock()
						for i := range frame {
							frame[i] = 0xFF
						}
					} else {
						ulawBufMu.Lock()
						if len(ulawQueue) >= 160 {
							copy(frame, ulawQueue[:160])
							ulawQueue = append(ulawQueue[:0], ulawQueue[160:]...)
						} else {
							for i := range frame {
								frame[i] = 0xFF
							}
						}
						ulawBufMu.Unlock()
					}
					_ = audioTrack.WriteSample(media.Sample{Data: frame, Duration: 20 * time.Millisecond})
				}
			}
		}()

		// Wait for ICE to connect (max 15s)
		select {
		case <-iceConnected:
			markListening()
		case msg := <-iceFailed:
			fail("network", msg)
			return
		case <-time.After(15 * time.Second):
			fail("network", "Voice audio could not connect (ICE timed out).")
			return
		case <-ctx.Done():
			return
		}
	} else {
		// ---- WebSocket PCM mode (OpenAI API key auth) ----
		sendJSON(map[string]interface{}{"type": "status", "state": "connecting", "message": "Connecting voice…"})
		startParams, _ := json.Marshal(map[string]interface{}{
			"threadId":       threadID,
			"outputModality": "audio",
			"transport":      map[string]string{"type": "websocket"},
		})
		sctx, scancel := context.WithTimeout(ctx, 20*time.Second)
		_, err := m.Call(sctx, "thread/realtime/start", startParams)
		scancel()
		if err != nil {
			code, msg := classifyCodexVoiceError(err)
			fail(code, msg)
			return
		}
		defer stopRealtime()

		startTimer := time.NewTimer(15 * time.Second)
		defer startTimer.Stop()
		for {
			select {
			case ev := <-evCh:
				switch ev.method {
				case "thread/realtime/started":
					markListening()
					goto liveLoop
				case "thread/realtime/error":
					var p struct {
						Message string `json:"message"`
					}
					_ = json.Unmarshal(ev.params, &p)
					code, msg := classifyCodexVoiceError(errors.New(p.Message))
					fail(code, msg)
					return
				case "thread/realtime/closed":
					fail("other", "Codex closed the voice session before it started.")
					return
				}
			case <-startTimer.C:
				fail("network", "Timed out waiting for Codex voice to start.")
				return
			case <-ctx.Done():
				return
			}
		}
	}

liveLoop:
	// Pump Codex realtime notifications → client WebSocket
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-evCh:
				switch ev.method {
				case "thread/realtime/started":
					markListening()
				case "thread/realtime/transcript/delta":
					var p struct {
						Role  string `json:"role"`
						Delta string `json:"delta"`
					}
					if json.Unmarshal(ev.params, &p) == nil && p.Delta != "" {
						role := "agent"
						if strings.EqualFold(p.Role, "user") {
							role = "user"
						}
						sendJSON(map[string]interface{}{
							"type":  "transcript",
							"role":  role,
							"text":  p.Delta,
							"delta": true,
							"final": false,
						})
					}
				case "thread/realtime/transcript/done":
					var p struct {
						Role string `json:"role"`
						Text string `json:"text"`
					}
					if json.Unmarshal(ev.params, &p) == nil && p.Text != "" {
						role := "agent"
						if strings.EqualFold(p.Role, "user") {
							role = "user"
						}
						sendJSON(map[string]interface{}{
							"type":  "transcript",
							"role":  role,
							"text":  p.Text,
							"delta": false,
							"final": true,
						})
					}
				case "thread/realtime/outputAudio/delta":
					if atomic.LoadInt32(&useWebSocketTransport) != 0 {
						var p struct {
							Audio struct {
								Data       string `json:"data"`
								SampleRate int    `json:"sampleRate"`
							} `json:"audio"`
						}
						if json.Unmarshal(ev.params, &p) == nil && p.Audio.Data != "" {
							if raw, err := base64.StdEncoding.DecodeString(p.Audio.Data); err == nil {
								sendAudio(raw)
							}
						}
					}
				case "thread/realtime/error":
					var p struct {
						Message string `json:"message"`
					}
					_ = json.Unmarshal(ev.params, &p)
					code, msg := classifyCodexVoiceError(errors.New(p.Message))
					fail(code, msg)
					cancel()
					return
				case "thread/realtime/closed":
					var p struct {
						Reason string `json:"reason"`
					}
					_ = json.Unmarshal(ev.params, &p)
					if p.Reason == "" || p.Reason == "requested" {
						sendJSON(map[string]interface{}{"type": "status", "state": "stopping", "message": "Call ended"})
					} else {
						fail("other", "Codex voice ended: "+p.Reason)
					}
					cancel()
					return
				}
			}
		}
	}()

	// Wait until the client disconnects, sends stop, or Codex closes the realtime session
	select {
	case <-clientDone:
	case <-ctx.Done():
	}
}

// classifyCodexVoiceError maps raw app-server / OpenAI JSON errors into clean, user-facing messages and problem codes.
func classifyCodexVoiceError(err error) (code string, msg string) {
	if err == nil {
		return "other", "Voice call failed."
	}
	raw := strings.TrimSpace(err.Error())
	// Unwrap nested OpenAI JSON error if present
	if idx := strings.Index(raw, "{"); idx >= 0 {
		var oai struct {
			Error *struct {
				Message string `json:"message"`
				Code    string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(raw[idx:]), &oai) == nil && oai.Error != nil && oai.Error.Message != "" {
			raw = oai.Error.Message
		}
	}
	low := strings.ToLower(raw)
	switch {
	case errors.Is(err, errNotInstalled) || strings.Contains(low, "not installed") || strings.Contains(low, "codex not found"):
		return "not_installed", "Codex CLI is not installed. Install it in Settings → Codex."
	case strings.Contains(low, "-32601") || strings.Contains(low, "method not found") || strings.Contains(low, "unknown method") || strings.Contains(low, "unknown variant"):
		return "update_codex", "Your Codex CLI version does not support voice calls. Update Codex CLI in Settings → Codex."
	case strings.Contains(low, "api key auth") || strings.Contains(low, "unauthorized") || strings.Contains(low, "401") || strings.Contains(low, "not signed in") || strings.Contains(low, "login"):
		return "auth", "Codex voice call requires signing in to Codex (Settings → Codex → Sign in)."
	case strings.Contains(low, "403") || strings.Contains(low, "forbidden") || strings.Contains(low, "plan") || strings.Contains(low, "entitlement"):
		return "auth", "Voice calls are not enabled for this Codex account: " + raw
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline") || strings.Contains(low, "eof") || strings.Contains(low, "connection refused"):
		return "network", "Could not connect to Codex voice: " + raw
	default:
		if len(raw) > 260 {
			raw = raw[:260] + "…"
		}
		return "other", fmt.Sprintf("%s", raw)
	}
}

// ----------------------------------------------------------------------------- pure-Go RTP + G.711 PCMU DSP

func rtpPayload(pkt []byte) []byte {
	if len(pkt) < 12 {
		return nil
	}
	cc := int(pkt[0] & 0x0F)
	ext := (pkt[0] & 0x10) != 0
	pad := (pkt[0] & 0x20) != 0
	off := 12 + cc*4
	if off > len(pkt) {
		return nil
	}
	if ext {
		if off+4 > len(pkt) {
			return nil
		}
		extLen := int(binary.BigEndian.Uint16(pkt[off+2:off+4])) * 4
		off += 4 + extLen
		if off > len(pkt) {
			return nil
		}
	}
	end := len(pkt)
	if pad {
		p := int(pkt[end-1])
		if p > 0 && end-p >= off {
			end -= p
		}
	}
	return pkt[off:end]
}

// encodePCM16kToPCMU8k downsamples 16 kHz s16le mono PCM to 8 kHz (2-sample average) and encodes to G.711 u-law.
func encodePCM16kToPCMU8k(pcm16k []byte) []byte {
	samples16 := len(pcm16k) / 2
	samples8 := samples16 / 2
	if samples8 == 0 {
		return nil
	}
	out := make([]byte, samples8)
	for i := 0; i < samples8; i++ {
		s0 := int32(int16(binary.LittleEndian.Uint16(pcm16k[i*4 : i*4+2])))
		s1 := int32(int16(binary.LittleEndian.Uint16(pcm16k[i*4+2 : i*4+4])))
		avg := int16((s0 + s1) >> 1)
		out[i] = linearToULaw(avg)
	}
	return out
}

// decodePCMU8kToPCM24k decodes 8 kHz G.711 u-law and smoothly upsamples 3x (linear interpolation) to 24 kHz s16le mono.
func decodePCMU8kToPCM24k(ulaw []byte, prev int16) ([]byte, int16) {
	if len(ulaw) == 0 {
		return nil, prev
	}
	out := make([]byte, len(ulaw)*3*2)
	p := int32(prev)
	for i, b := range ulaw {
		cur := int32(uLawToLinear(b))
		s0 := int16((p*2 + cur) / 3)
		s1 := int16((p + cur*2) / 3)
		s2 := int16(cur)
		base := i * 6
		binary.LittleEndian.PutUint16(out[base:base+2], uint16(s0))
		binary.LittleEndian.PutUint16(out[base+2:base+4], uint16(s1))
		binary.LittleEndian.PutUint16(out[base+4:base+6], uint16(s2))
		p = cur
	}
	return out, int16(p)
}

// ITU-T G.711 u-law encode (16-bit signed linear → 8-bit u-law)
func linearToULaw(sample int16) byte {
	const bias = 0x84
	const clip = 32635
	sign := byte(0)
	s := int32(sample)
	if s < 0 {
		sign = 0x80
		s = -s
	}
	if s > clip {
		s = clip
	}
	s += bias
	exp := byte(7)
	for mask := int32(0x4000); (s&mask) == 0 && exp > 0; mask >>= 1 {
		exp--
	}
	mant := byte((s >> (exp + 3)) & 0x0F)
	return ^(sign | (exp << 4) | mant)
}

// ITU-T G.711 u-law decode (8-bit u-law → 16-bit signed linear)
func uLawToLinear(u byte) int16 {
	u = ^u
	sign := u & 0x80
	exp := (u >> 4) & 0x07
	mant := u & 0x0F
	t := (int32(mant)<<3 + 0x84) << exp
	t -= 0x84
	if sign != 0 {
		return int16(-t)
	}
	return int16(t)
}

// ----------------------------------------------------------------------------- Android-safe WebRTC transport.Net

// androidSafeNet avoids netlink RTM_GETLINK (blocked by SELinux on Android 11+ with
// "route ip+net: netlinkrib: permission denied") when stdnet.NewNet() cannot enumerate interfaces.
type androidSafeNet struct {
	*stdnet.Net
	ifaces []*transport.Interface
}

func (a *androidSafeNet) Interfaces() ([]*transport.Interface, error) {
	return a.ifaces, nil
}

func (a *androidSafeNet) InterfaceByIndex(index int) (*transport.Interface, error) {
	for _, ifc := range a.ifaces {
		if ifc.Index == index {
			return ifc, nil
		}
	}
	return nil, errors.New("interface not found")
}

func (a *androidSafeNet) InterfaceByName(name string) (*transport.Interface, error) {
	for _, ifc := range a.ifaces {
		if ifc.Name == name {
			return ifc, nil
		}
	}
	return nil, errors.New("interface not found")
}

func newWebRTCNet() transport.Net {
	if runtime.GOOS == "android" {
		// With CGO_ENABLED=0, anet cannot call android_get_device_api_level() and defaults to 0,
		// falling back to net.Interfaces() (netlink) which Android 11+ SELinux denies.
		anet.SetAndroidVersion(14)
	}
	if n, err := stdnet.NewNet(); err == nil {
		if ifaces, err := n.Interfaces(); err == nil && len(ifaces) > 0 {
			return n
		}
	}
	return &androidSafeNet{
		Net:    &stdnet.Net{},
		ifaces: syntheticWebRTCInterfaces(),
	}
}

func syntheticWebRTCInterfaces() []*transport.Interface {
	var out []*transport.Interface
	// Discover active outbound local IPv4 without touching netlink
	if conn, err := net.DialTimeout("udp4", "1.1.1.1:443", 2*time.Second); err == nil {
		if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok && ua.IP != nil && !ua.IP.IsLoopback() {
			ifc := transport.NewInterface(net.Interface{
				Index: 1,
				MTU:   1500,
				Name:  "wlan0",
				Flags: net.FlagUp | net.FlagBroadcast | net.FlagMulticast,
			})
			ifc.AddAddress(&net.IPNet{IP: ua.IP, Mask: net.CIDRMask(24, 32)})
			out = append(out, ifc)
		}
		_ = conn.Close()
	}
	lo := transport.NewInterface(net.Interface{
		Index: 2,
		MTU:   65536,
		Name:  "lo",
		Flags: net.FlagUp | net.FlagLoopback,
	})
	lo.AddAddress(&net.IPNet{IP: net.IPv4(127, 0, 0, 1), Mask: net.CIDRMask(8, 32)})
	out = append(out, lo)
	return out
}
