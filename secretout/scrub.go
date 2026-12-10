package secretout

import (
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// ScrubError returns err with every occurrence of the given secret values in
// its text replaced by Redacted. Errors that quote what a step was given need
// it: a failed Playwright Fill puts the filled value in its call log, and a
// *url.Error quotes the whole URL. errors.Is and errors.As still reach err.
func ScrubError(err error, values ...string) error {
	if err == nil {
		return nil
	}
	text := Scrub(err.Error(), values...)
	if text == err.Error() {
		return err
	}
	return &scrubbedError{text: text, err: err}
}

// Scrub replaces every occurrence of the given secret values in text with
// Redacted, also where a value appears quoted or URL-escaped.
func Scrub(text string, values ...string) string {
	var forms []string
	for _, value := range values {
		if value == "" {
			continue
		}
		forms = append(forms, value, url.QueryEscape(value), url.PathEscape(value), unquoted(strconv.Quote(value)))
		if quoted, err := json.Marshal(value); err == nil {
			forms = append(forms, unquoted(string(quoted)))
		}
	}
	// Longest first, so a value that is part of another leaves none of it behind.
	slices.SortFunc(forms, func(a, b string) int { return len(b) - len(a) })
	for _, form := range forms {
		text = strings.ReplaceAll(text, form, Redacted)
	}
	return text
}

func unquoted(s string) string { return s[1 : len(s)-1] }

type scrubbedError struct {
	text string
	err  error
}

func (e *scrubbedError) Error() string { return e.text }
func (e *scrubbedError) Unwrap() error { return e.err }
