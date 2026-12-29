package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"inference-gateway/internal/chatdb"
)

const saveTimeout = 10 * time.Second

// answer is what the model has said so far.
type answer struct {
	model string
	text  strings.Builder
	whole bool // the model came to its end
}

// add takes in one JSON object from the model: a part of a stream, which has a delta,
// or a complete answer, which has a message. It ignores anything else.
func (a *answer) add(data []byte) {
	type content struct {
		Content string `json:"content"`
	}
	var part struct {
		Model   string `json:"model"`
		Choices []struct {
			Index        int     `json:"index"`
			Delta        content `json:"delta"`
			Message      content `json:"message"`
			FinishReason string  `json:"finish_reason"` // empty until the last part
		} `json:"choices"`
	}
	if json.Unmarshal(data, &part) != nil { // such as [DONE]
		return
	}
	for _, c := range part.Choices {
		if c.Index != 0 { // the client asked for several answers; the first one counts
			continue
		}
		a.model = part.Model
		a.text.WriteString(c.Delta.Content + c.Message.Content)
		a.whole = a.whole || c.FinishReason != ""
	}
}

// recorder is the body of a streamed answer. It passes every byte on unchanged and
// collects the answer on the way.
type recorder struct {
	io.ReadCloser
	answer *answer
	line   []byte // the start of a line, until the rest arrives
	save   func() // does nothing the second time
}

func (rec *recorder) Read(p []byte) (int, error) {
	n, err := rec.ReadCloser.Read(p)
	rec.line = append(rec.line, p[:n]...)
	for {
		line, rest, ok := bytes.Cut(rec.line, []byte("\n"))
		if !ok {
			break
		}
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			rec.answer.add(data)
		}
		rec.line = rest
	}
	if rec.answer.whole {
		// Before the client sees the end: it may ask the next question at once, and
		// that needs this answer in its history.
		rec.save()
	}
	return n, err
}

// Close stops the model if it is still writing, and saves an answer that broke off.
func (rec *recorder) Close() error {
	err := rec.ReadCloser.Close()
	rec.save()
	return err
}

// store saves the question, and the answer in resp once it is there: a stream while
// resp.Body is read and closed, any other answer now. After an error the caller must
// still close resp.Body.
func (wk *worker) store(ctx context.Context, sessionID string, question message, resp *http.Response) error {
	stream := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	var body []byte
	if !stream {
		// All of it comes first. If it breaks off, the gateway tries the request
		// again, and the question must not be stored twice.
		var err error
		if body, err = io.ReadAll(resp.Body); err != nil {
			return fmt.Errorf("read the model's answer: %w", err)
		}
	}
	_, err := wk.chats.AddMessage(ctx, sessionID, chatdb.Message{
		Role: question.Role, Content: string(question.Content), Status: chatdb.Complete,
	})
	if err != nil {
		return err
	}
	a := &answer{}
	save := sync.OnceFunc(func() { wk.saveAnswer(ctx, sessionID, a) })
	if stream {
		resp.Body = &recorder{ReadCloser: resp.Body, answer: a, save: save}
		return nil
	}
	a.add(body)
	a.whole = true
	save()
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return nil
}

// saveAnswer saves what there is of the answer, even if the user has left. If that
// fails, the user still gets the answer, so the error only goes to the log.
func (wk *worker) saveAnswer(ctx context.Context, sessionID string, a *answer) {
	if a.text.Len() == 0 {
		return
	}
	m := chatdb.Message{Role: "assistant", Model: a.model, Status: chatdb.CutOff}
	if a.whole {
		m.Status = chatdb.Complete
	}
	content, err := json.Marshal(a.text.String())
	if err == nil {
		m.Content = string(content)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
		defer cancel()
		_, err = wk.chats.AddMessage(ctx, sessionID, m)
	}
	if err != nil {
		slog.Error("saving an answer failed", "error", err)
	}
}
