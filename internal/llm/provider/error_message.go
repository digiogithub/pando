package provider

import (
	"bytes"
	"encoding/json"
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
// the provider's own message and the status instead. What Pando added around it,
// such as how to log in again, stays. Any other error is returned as it is.
// Callers log the original: it has the details.
func PresentError(err error) error {
	answers := sdkErrors(err)
	if len(answers) == 0 {
		return err
	}
	text := err.Error()
	for _, answer := range answers {
		short := shortMessage(answer)
		if full := answer.Error(); strings.Contains(text, full) {
			text = strings.ReplaceAll(text, full, short)
		} else if !strings.Contains(text, short) {
			// Described in some other way: what it holds is unknown.
			text = short
		}
	}
	return &presentedError{text: text, err: err}
}

// sdkErrors returns every provider answer in err, also in joined errors.
func sdkErrors(err error) []error {
	switch e := err.(type) {
	case nil, *presentedError:
		return nil // already fit to show
	case *openai.Error:
		if e == nil {
			return nil
		}
		return []error{e}
	case *anthropic.Error:
		if e == nil {
			return nil
		}
		return []error{e}
	case interface{ Unwrap() []error }:
		var out []error
		for _, inner := range e.Unwrap() {
			out = append(out, sdkErrors(inner)...)
		}
		return out
	case interface{ Unwrap() error }:
		return sdkErrors(e.Unwrap())
	}
	return nil
}

// shortMessage is the provider's own message and the status.
func shortMessage(err error) string {
	status, body := 0, ""
	switch e := err.(type) {
	case *openai.Error:
		// The SDK keeps only the "error" object; some gateways answer with a
		// message at the root, which is only in the response.
		status, body = e.StatusCode, responseBody(e.Response)
		if body == "" {
			body = e.RawJSON()
		}
	case *anthropic.Error:
		status, body = e.StatusCode, e.RawJSON()
	}
	label := strings.TrimSpace(fmt.Sprintf("%d %s", status, http.StatusText(status)))
	if msg := bodyMessage(body); msg != "" {
		return fmt.Sprintf("%s (%s)", msg, label)
	}
	return "the model provider answered " + label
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
