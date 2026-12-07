package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// listNow is the fixed clock for --since tests. Entries in listMock were
// created or last updated 2h, 3d, 5m and 30d before it.
var listNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) string { return listNow.Add(-d).Format(time.RFC3339) }

func listMock() *mockCaller {
	return &mockCaller{
		onCall: func(method string, params map[string]any) (any, error) {
			return []map[string]any{
				{"name": "anthropic-api-key", "display_name": "Anthropic API key", "description": "personal account", "confirm": true, "tags": []string{}, "created": ago(2 * time.Hour)},
				{"name": "anthropic-api-key-work", "display_name": "Anthropic API key (work)", "description": "", "confirm": true, "tags": []string{"project:acme"}, "created": ago(30 * 24 * time.Hour), "updated": ago(3 * 24 * time.Hour)},
				{"name": "openrouter-api-key", "display_name": "OpenRouter", "description": "", "confirm": false, "tags": []string{"llm", "Project:Acme"}, "created": ago(30 * 24 * time.Hour), "updated": ago(5 * time.Minute)},
				{"name": "gh-pat", "display_name": "GitHub PAT", "description": "Read-only token for private repos", "confirm": false, "tags": []string{"github"}, "created": ago(30 * 24 * time.Hour)},
			}, nil
		},
	}
}

func listJSON(t *testing.T, terms ...string) []string {
	t.Helper()
	return listJSONWith(t, listOptions{Terms: terms})
}

func listJSONWith(t *testing.T, opts listOptions) []string {
	t.Helper()
	opts.Now = listNow
	prev := jsonFlag
	jsonFlag = true
	t.Cleanup(func() { jsonFlag = prev })

	var buf bytes.Buffer
	if err := runList(listMock(), opts, &buf); err != nil {
		t.Fatal(err)
	}
	var got []secretMetadata
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %s", buf.String())
	}
	names := []string{}
	for _, s := range got {
		names = append(names, s.Name)
	}
	return names
}

func TestList_NoTermsListsAll(t *testing.T) {
	if got := listJSON(t); len(got) != 4 {
		t.Errorf("expected 4 entries, got %v", got)
	}
}

func TestList_TermMatchesEveryField(t *testing.T) {
	cases := map[string]string{
		"OPENROUTER": "openrouter-api-key", // name, case-insensitive
		"github pat": "gh-pat",             // display name
		"private":    "gh-pat",             // description
		"llm":        "openrouter-api-key", // tag
	}
	for term, want := range cases {
		got := listJSON(t, term)
		if len(got) != 1 || got[0] != want {
			t.Errorf("term %q: got %v, want [%s]", term, got, want)
		}
	}
}

// Several terms match any of them, so one call can sweep synonyms
// ("aws amazon") instead of piping the full list into a filter.
func TestList_SeveralTermsMatchAny(t *testing.T) {
	got := listJSON(t, "github", "openrouter")
	if strings.Join(got, ",") != "openrouter-api-key,gh-pat" {
		t.Errorf("got %v", got)
	}
}

func TestList_ShowsEveryMatch(t *testing.T) {
	got := listJSON(t, "anthropic")
	if len(got) != 2 {
		t.Errorf("expected both Anthropic keys, got %v", got)
	}
}

func TestList_NoMatchJSONIsEmptyArray(t *testing.T) {
	prev := jsonFlag
	jsonFlag = true
	t.Cleanup(func() { jsonFlag = prev })

	var buf bytes.Buffer
	if err := runList(listMock(), listOptions{Terms: []string{"stripe"}}, &buf); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "[]\n" {
		t.Errorf("got %q, want %q", buf.String(), "[]\n")
	}
}

func TestList_NoMatchText(t *testing.T) {
	var buf bytes.Buffer
	if err := runList(listMock(), listOptions{Terms: []string{"stripe"}}, &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `No secrets match "stripe"`) {
		t.Errorf("got %q", buf.String())
	}
}

// --tag keeps entries that carry every given tag, compared whole and
// ignoring case, so a project's entries come back without a term search
// that would also match "acme" in a description.
func TestList_TagFilterIsExactAndIgnoresCase(t *testing.T) {
	got := listJSONWith(t, listOptions{Tags: []string{"project:acme"}})
	if strings.Join(got, ",") != "anthropic-api-key-work,openrouter-api-key" {
		t.Errorf("got %v", got)
	}
	if got := listJSONWith(t, listOptions{Tags: []string{"project"}}); len(got) != 0 {
		t.Errorf("partial tag matched: %v", got)
	}
}

func TestList_SeveralTagsMustAllMatch(t *testing.T) {
	got := listJSONWith(t, listOptions{Tags: []string{"project:acme", "llm"}})
	if strings.Join(got, ",") != "openrouter-api-key" {
		t.Errorf("got %v", got)
	}
}

func TestList_TagAndTermsCombine(t *testing.T) {
	got := listJSONWith(t, listOptions{Terms: []string{"anthropic"}, Tags: []string{"project:acme"}})
	if strings.Join(got, ",") != "anthropic-api-key-work" {
		t.Errorf("got %v", got)
	}
}

// --since counts an entry as changed when it was created or last updated
// inside the window.
func TestList_SinceUsesLatestOfCreatedAndUpdated(t *testing.T) {
	cases := map[time.Duration]string{
		10 * time.Minute:   "openrouter-api-key",
		3 * time.Hour:      "anthropic-api-key,openrouter-api-key",
		4 * 24 * time.Hour: "anthropic-api-key,anthropic-api-key-work,openrouter-api-key",
	}
	for since, want := range cases {
		got := listJSONWith(t, listOptions{Since: since})
		if strings.Join(got, ",") != want {
			t.Errorf("since %s: got %v, want %s", since, got, want)
		}
	}
}

func TestList_JSONCarriesTimestamps(t *testing.T) {
	prev := jsonFlag
	jsonFlag = true
	t.Cleanup(func() { jsonFlag = prev })

	var buf bytes.Buffer
	if err := runList(listMock(), listOptions{Terms: []string{"github", "openrouter"}, Now: listNow}, &buf); err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got[0]["created"] != ago(30*24*time.Hour) || got[0]["updated"] != ago(5*time.Minute) {
		t.Errorf("openrouter timestamps: %v", got[0])
	}
	if _, ok := got[1]["updated"]; ok {
		t.Errorf("never-edited entry should omit updated: %v", got[1])
	}
	if _, ok := got[0]["value"]; ok {
		t.Error("list must never carry a value")
	}
}
