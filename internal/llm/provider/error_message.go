package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go"
)

// maxErrorMessage bounds what a provider can put in front of the person.
const maxErrorMessage = 500

// presentedError shows a short text and still unwraps to the provider's error.
type presentedError struct {
	text string
	err  error
}

func (e *presentedError) Error() string { return e.text }
func (e *presentedError) Unwrap() error { return e.err }

// PresentError returns err with a text fit for the chat. The SDKs describe an
// HTTP failure with the request URL and the whole response body; the person gets
// the provider's own message and the status instead. Any other error is returned
// as it is. Callers log the original: it has the details.
func PresentError(err error) error {
	status, body := 0, ""
	var oe *openai.Error
	var ae *anthropic.Error
	switch {
	case errors.As(err, &oe) && oe != nil:
		// The SDK keeps only the "error" object; some gateways answer with a
		// message at the root, which is only in the response.
		status, body = oe.StatusCode, responseBody(oe.Response)
		if body == "" {
			body = oe.RawJSON()
		}
	case errors.As(err, &ae) && ae != nil:
		status, body = ae.StatusCode, ae.RawJSON()
	default:
		return err
	}

	label := strings.TrimSpace(fmt.Sprintf("%d %s", status, http.StatusText(status)))
	text := "the model provider answered " + label
	if msg := bodyMessage(body); msg != "" {
		text = fmt.Sprintf("%s (%s)", msg, label)
	}
	return &presentedError{text: text, err: err}
}

// bodyMessage finds the message in the shapes providers use: error.message,
// error as plain text, and message at the root.
func bodyMessage(body string) string {
	var root struct {
		Error   json.RawMessage `json:"error"`
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal([]byte(body), &root) != nil {
		return ""
	}
	var nested struct {
		Message json.RawMessage `json:"message"`
	}
	_ = json.Unmarshal(root.Error, &nested) // "error" may be plain text
	for _, raw := range []json.RawMessage{nested.Message, root.Error, root.Message} {
		var msg string
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}
		if msg = strings.Join(strings.Fields(msg), " "); msg == "" {
			continue
		}
		if runes := []rune(msg); len(runes) > maxErrorMessage {
			msg = string(runes[:maxErrorMessage]) + "…"
		}
		return msg
	}
	return ""
}

// responseBody reads the body the SDK left in memory and puts it back.
func responseBody(res *http.Response) string {
	if res == nil || res.Body == nil {
		return ""
	}
	data, err := io.ReadAll(res.Body)
	res.Body = io.NopCloser(bytes.NewReader(data))
	if err != nil {
		return ""
	}
	return string(data)
}
