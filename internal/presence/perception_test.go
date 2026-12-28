package presence

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/oned"
	"github.com/makiuchi-d/gozxing/qrcode"

	"github.com/Wayne997035/wayneblacktea/v3/internal/perception"
	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

// codeJPEG is an uploadable picture of one code.
func codeJPEG(t *testing.T, w gozxing.Writer, format gozxing.BarcodeFormat, content string) []byte {
	t.Helper()
	code, err := w.Encode(content, format, 500, 400, nil)
	if err != nil {
		t.Fatalf("draw: %v", err)
	}
	canvas := image.NewGray(image.Rect(0, 0, 700, 600))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	b := code.Bounds()
	draw.Draw(canvas, image.Rect(100, 100, 100+b.Dx(), 100+b.Dy()), code, b.Min, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return buf.Bytes()
}

// seenRun is a completed run whose reply was parsed as the router does it.
func seenRun(t *testing.T, reply string) runtime.Run {
	t.Helper()
	answer, report, err := perception.Parse(reply)
	if err != nil {
		t.Errorf("Parse(%q): %v", reply, err)
	}
	run := completedRun(answer, 1)
	run.Perception = &report
	return run
}

// replies is an ImageStarter answering the n-th call with the n-th reply.
func replies(t *testing.T, all ...string) *imageRecorder {
	t.Helper()
	r := newImageRecorder()
	r.fn = func(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
		return seenRun(t, all[min(n, len(all))-1]), nil
	}
	return r
}

// perceptionOf is the raw "perception" of a result frame, "" without the key.
func perceptionOf(t *testing.T, f rframe) string {
	t.Helper()
	raw, err := json.Marshal(f.Payload["perception"])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, ok := f.Payload["perception"]; !ok {
		return ""
	}
	return string(raw)
}

// wantPerception compares the "perception" of a result key by key.
func wantPerception(t *testing.T, f rframe, want string) {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(want), &v); err != nil {
		t.Fatalf("want: %v", err)
	}
	sorted, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if got := perceptionOf(t, f); got != string(sorted) {
		t.Errorf("perception = %s, want %s", got, sorted)
	}
}

// [F1224-583] What was seen travels with the one result of its own reply.
func TestPresencePerception_ResultCarriesIt(t *testing.T) {
	const (
		ean    = "4710088412348"
		noCode = "A decoder found no readable barcode or QR code in this image."
		reply1 = `{"answer":"one","text":["500 g"],"entities":[{"name":"oats","basis":"code"}],"uncertainty":["date"]}`
		reply2 = `{"answer":"two","text":[],"entities":[{"name":"cereal","basis":"appearance"}],"uncertainty":[]}`
	)
	barcode := func(t *testing.T) []byte {
		t.Helper()
		return codeJPEG(t, oned.NewEAN13Writer(), gozxing.BarcodeFormat_EAN_13, ean[:12])
	}
	setup := func(t *testing.T, starter RunStarter, retry RunStarter) (*testEnv, *websocket.Conn) {
		t.Helper()
		env := imageEnv(t, Config{Starter: starter, Retry: retry}, true)
		conn, _ := env.mustConnect()
		return env, conn
	}
	const codes = `[{"format":"ean_13","value":"` + ean + `"}]`

	t.Run("with a code", func(t *testing.T) {
		starter, strong := replies(t, reply1), replies(t, reply2)
		env, conn := setup(t, starter, strong)
		first := askImage(t, conn, "what is it?", env.upload(barcode(t)))
		if note := starter.image(1).Note; !strings.Contains(note, "- EAN-13: "+ean) {
			t.Errorf("note = %q, want the number", note)
		}
		wantPerception(t, first, `{"codes":`+codes+`,"text":["500 g"],`+
			`"entities":[{"name":"oats","basis":"code"}],"uncertainty":["date"]}`)
		again := retryTurn(t, conn, first.str("turn_id"))
		wantResult(t, again, map[string]any{"retry": true, "version": 2, "text": "two"})
		wantPerception(t, again, `{"codes":`+codes+`,"text":[],`+
			`"entities":[{"name":"cereal","basis":"appearance"}],"uncertainty":[]}`)
		if starter.image(1).Note != strong.image(1).Note {
			t.Errorf("re-answer note = %q", strong.image(1).Note)
		}
	})
	t.Run("picture dropped during the run", func(t *testing.T) {
		starter := replies(t, reply1)
		env, conn := setup(t, starter, nil)
		store := env.hub.routes.images
		imageID := env.upload(barcode(t))
		starter.fn = func(int, []runtime.ChatMessage) (runtime.Run, error) {
			store.mu.Lock()
			store.dropLocked(uuid.MustParse(imageID))
			store.mu.Unlock()
			return seenRun(t, reply2), nil
		}
		wantPerception(t, askImage(t, conn, "what is it?", imageID), `{"codes":`+codes+`,"text":[],`+
			`"entities":[{"name":"cereal","basis":"appearance"}],"uncertainty":[]}`)
	})
	t.Run("no code", func(t *testing.T) {
		starter := replies(t, reply1)
		env, conn := setup(t, starter, nil)
		got := askImage(t, conn, "what is it?", env.upload(jpegOf(t, 24, 24)))
		if note := starter.image(1).Note; note != noCode {
			t.Errorf("note = %q", note)
		}
		wantPerception(t, got, `{"codes":[],"text":["500 g"],`+
			`"entities":[{"name":"oats","basis":"appearance"}],"uncertainty":["date"]}`)
	})
	t.Run("no code, sorted again", func(t *testing.T) {
		env, conn := setup(t, replies(t, `{"answer":"a","text":["t"],`+
			`"entities":[{"name":"A","basis":"code"},{"name":"B","basis":"label"}]}`), nil)
		wantPerception(t, askImage(t, conn, "what is it?", env.upload(jpegOf(t, 24, 24))),
			`{"codes":[],"text":["t"],"entities":[{"name":"B","basis":"label"},`+
				`{"name":"A","basis":"appearance"}],"uncertainty":[]}`)
	})
	t.Run("no code, plain text", func(t *testing.T) {
		env, conn := setup(t, replies(t, "just words"), nil)
		got := askImage(t, conn, "what is it?", env.upload(jpegOf(t, 24, 24)))
		// Empty lists, never null.
		want := `{"codes":[],"entities":[],"text":[],"uncertainty":[]}`
		if p := perceptionOf(t, got); p != want {
			t.Errorf("perception = %s, want %s (%s)", p, want, got.raw)
		}
	})
	t.Run("no key without a picture or an answer", func(t *testing.T) {
		starter := replies(t, reply1)
		starter.fn = func(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
			run := seenRun(t, reply1)
			if n == 2 {
				run.Status, run.ErrorCode = runtime.StatusFailed, "model_error"
			}
			return run, nil
		}
		env, conn := setup(t, starter, nil)
		if p := perceptionOf(t, ask(t, conn, "no picture")); p != "" {
			t.Errorf("without a picture: %s", p)
		}
		failed := askImage(t, conn, "fails", env.upload(barcode(t)))
		wantResult(t, failed, map[string]any{"status": string(runtime.StatusFailed)})
		if p := perceptionOf(t, failed); p != "" {
			t.Errorf("failed: %s", p)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		starter := heldImages{imageRecorder: newImageRecorder(), h: newHeld()}
		env, conn := setup(t, starter, nil)
		imageID := env.upload(barcode(t))
		startRun(t, conn, starter.h, func() { sendImageText(t, conn, "never mind", imageID) })
		sendInterrupt(t, conn)
		stopped(t, conn, false) // no result frame at all
		if p := perceptionOf(t, ask(t, conn, "next")); p != "" {
			t.Errorf("after a stop: %s", p)
		}
	})
}

// [F1224-584] Nothing of what was seen is stored, logged or told to later
// turns.
func TestPresencePerception_NothingPersisted(t *testing.T) {
	const (
		code, text  = "SENTINELCODE", "SENTINELTEXT"
		name, doubt = "SENTINELNAME", "SENTINELDOUBT"
		reply       = `{"answer":"fine","text":["` + text + `"],"entities":[{"name":"` + name +
			`","basis":"label"}],"uncertainty":["` + doubt + `"]}`
	)
	logs := captureLog(t)
	st := newStore(t)
	starter := replies(t, reply)
	env := imageEnv(t, Config{Starter: starter, Store: st}, true)
	conn, id := env.mustConnect()
	got := askImage(t, conn, "what is it?",
		env.upload(codeJPEG(t, qrcode.NewQRCodeWriter(), gozxing.BarcodeFormat_QR_CODE, code)))
	sentinels := []string{code, text, name, doubt}
	for _, s := range sentinels {
		if !strings.Contains(string(got.raw), s) {
			t.Fatalf("the result lacks %s, the check would be empty: %s", s, got.raw)
		}
	}

	rec, ok := row(t, st, id)
	if !ok || len(rec.Turns) != 1 {
		t.Fatalf("row = %v %+v, want the one turn", ok, rec)
	}
	stored, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal row: %v", err)
	}
	ask(t, conn, "and?")
	history, err := json.Marshal(starter.history(2))
	if err != nil {
		t.Fatalf("marshal history: %v", err)
	}
	env.leave(conn, id)
	_, frames := env.resume(id)
	summary, err := json.Marshal(summaryOf(t, frames))
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	for place, held := range map[string]string{
		"row": string(stored), "log": logs.String(), "history": string(history), "summary": string(summary),
	} {
		if place != "log" && !strings.Contains(held, "what is it?") {
			t.Errorf("%s does not hold the turn, the check would be empty: %s", place, held)
		}
		for _, s := range sentinels {
			if strings.Contains(held, s) {
				t.Errorf("the %s holds %s: %s", place, s, held)
			}
		}
	}
}
