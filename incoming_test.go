package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"maunium.net/go/mautrix/event"
)

func incomingText(t *testing.T, body string) *event.MessageEventContent {
	t.Helper()
	var m message
	if err := json.Unmarshal([]byte(sample), &m); err != nil {
		t.Fatal(err)
	}
	m.Payload.Parts[1].Parts[0].Body.Data = base64.RawURLEncoding.EncodeToString([]byte(body))
	return testClient(gmail{}).incoming(m).Data.Parts[0].Content
}

func TestOutlookChat(t *testing.T) {
	body := "Hi Pat,\r\n\r\n\r\nCan you check the totals?\r\n\r\n[cid:image01@example.org]\r\n\r\n" +
		"\u200b[https://cdn.example.org/icons/sheet.png]Budget & forecast.xlsx<https://docs.example.org/file?a=1&b=2>\u200b\r\n\r\n\r\n" +
		"Regards, \r\n\u200b\r\nSam\r\nTeam Assistant\r\n1234 | sam@example.org\r\n   \r\nOffice list\r\n" +
		"This email (including any attachments) is intended solely for the addressee.\r\n" +
		"________________________________\r\nFrom: Someone\r\nSent: Monday\r\nTo: Sam\r\nSubject: Totals\r\n\r\nOld message"
	msg := incomingText(t, body)
	for _, unwanted := range []string{"cid:", "sheet.png", "Office list", "Old message", "intended solely", "\u200b", "\n\n\n", "\r"} {
		if strings.Contains(msg.Body, unwanted) || strings.Contains(msg.FormattedBody, unwanted) {
			t.Errorf("chat still includes %q", unwanted)
		}
	}
	for _, want := range []string{"Hi Pat,\n\nCan you check the totals?", "Budget & forecast.xlsx", "https://docs.example.org/file?a=1&b=2", "sam@example.org", "Gmail", "#all/a0"} {
		if !strings.Contains(msg.Body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if msg.Format != event.FormatHTML || !strings.Contains(msg.FormattedBody, `href="https://docs.example.org/file?a=1&amp;b=2"`) || !strings.Contains(msg.FormattedBody, "Budget &amp; forecast.xlsx") || !strings.Contains(msg.FormattedBody, "Open in Gmail") {
		t.Errorf("missing safe formatted links: %q", msg.FormattedBody)
	}
}

func TestKeepForwardedMailAndPostscripts(t *testing.T) {
	history := "________________________________\nFrom: Someone\nSent: Monday\nTo: Sam\nSubject: Project\n\nThe actual question"
	for _, text := range []string{
		history,
		"FYI\n\n" + history,
		"Hi Pat,\nRegards,\nSam\nP.S. Don't miss this.\n" + history,
		"Hi Pat,\nRegards,\nSam\nP.S. Don't miss this.\nThis email is intended solely for you.\n" + history,
		"Hi Pat,\nRegards,\nOther\nThis email is intended solely for you.\n" + history,
		"Thanks,\nSam\nThis email is intended solely for you.\n" + history,
	} {
		if msg := incomingText(t, text); !strings.Contains(msg.Body, text) {
			t.Errorf("lost forwarded content: %s", msg.Body)
		}
	}
}

func TestEscapedIncomingLinks(t *testing.T) {
	msg := incomingText(t, "<img src=x onerror=alert(1)>\nSee https://example.net/a?a=1&b=2\n"+
		"[https://cdn.example.org/icon.png]Budget<javascript:alert(1)>\n"+
		"[https://cdn.example.org/icon.png]Budget<https://example.org@bad.example/file>\n"+
		"[cid:image001]")
	rich := msg.FormattedBody
	for _, bad := range []string{"<img", `href="javascript:`, `href="https://example.org@`, `href="https://cdn.example.org`, "cid:"} {
		if strings.Contains(rich, bad) {
			t.Errorf("unexpected content %q", bad)
		}
	}
	for _, want := range []string{"&lt;img", `href="https://example.net/a?a=1&amp;b=2"`, "View inline image in Gmail", "#all/a0"} {
		if !strings.Contains(rich, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestIncomingUnicodeLimit(t *testing.T) {
	msg := incomingText(t, strings.Repeat("界", 4001))
	if strings.Count(msg.Body, "界") != 4000 || !strings.Contains(msg.FormattedBody, "…") {
		t.Fatal("message preview length changed")
	}
}

func TestEscapeExpansionFallsBackToPlainText(t *testing.T) {
	body := strings.Repeat("<&>", 3900)
	msg := incomingText(t, body)
	if !strings.Contains(msg.Body, body) || msg.FormattedBody != "" || msg.Format != "" {
		t.Fatal("large HTML expansion must use plain text")
	}
}

func TestLinkPunctuation(t *testing.T) {
	msg := incomingText(t, "See https://example.org/Report_(final).")
	if !strings.Contains(msg.FormattedBody, `href="https://example.org/Report_(final)"`) {
		t.Fatal("changed URL path")
	}
}

func TestImageLabelsRespectLimit(t *testing.T) {
	msg := incomingText(t, strings.Repeat("[cid:x]", 1700))
	if len(msg.Body) > 12200 || !strings.Contains(msg.Body, "#all/a0") {
		t.Fatal("expanded image labels exceeded preview budget", len(msg.Body))
	}
}
