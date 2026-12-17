package main

import (
	"html"
	"net/url"
	"regexp"
	"strings"

	"maunium.net/go/mautrix/event"
)

var (
	blankLines  = regexp.MustCompile(`\n(?:[\t ]*\n)+`)
	inlineImage = regexp.MustCompile(`(?i)\[cid:[^\s\[\]]+\]`)
	// Outlook exports a file chip as [icon URL]filename<download URL>.
	fileChip       = regexp.MustCompile(`^\[https://[^\s\[\]<>]+\.(?:png|gif|svg)\]([^<>]+)<(https://[^\s<>]+)>$`)
	outlookHistory = regexp.MustCompile(`(?im)^_{8,}\nFrom: [^\n]+\nSent: [^\n]+\nTo: [^\n]+\n(?:Cc: [^\n]+\n)?Subject:`)
	signOff        = regexp.MustCompile(`(?im)^(?:(?:kind |best |warm )?regards|thanks|cheers|sincerely),?[ \t]*\n+`)
	disclaimer     = regexp.MustCompile(`(?im)^This email (?:\(including any attachments\) )?is intended solely for `)
	postscript     = regexp.MustCompile(`(?im)^[ \t]*p\.?s(?:\b|\.)`)
	webURL         = regexp.MustCompile(`(?:^|[ \t])https?://[^\s<>"'\[\]]+`)
)

// A sign-off alone is too weak: replies can contain postscripts and forwarded
// mail can be the entire point. Require the sender's own corporate footer.
func compactOutlook(body, sender string) (string, bool) {
	history := outlookHistory.FindStringIndex(body)
	if history == nil || sender == "" {
		return body, false
	}
	top := body[:history[0]]
	closing := signOff.FindStringIndex(top)
	if closing == nil || strings.TrimSpace(top[:closing[0]]) == "" {
		return body, false
	}
	name, footer, _ := strings.Cut(top[closing[1]:], "\n")
	if !strings.EqualFold(singleLine(name), sender) || !disclaimer.MatchString(footer) || postscript.MatchString(footer) {
		return body, false
	}
	return strings.TrimRight(top[:closing[0]], " \n"), true
}

func chatLink(target, label string) string {
	return `<a href="` + html.EscapeString(target) + `">` + html.EscapeString(label) + `</a>`
}

func webHost(target string) string {
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return u.Host
}

func formatLine(line string) string {
	var out strings.Builder
	start := 0
	for _, match := range webURL.FindAllStringIndex(line, -1) {
		target := strings.TrimRight(strings.TrimSpace(line[match[0]:match[1]]), ".,;:!?")
		if strings.Count(target, ")") > strings.Count(target, "(") {
			target = strings.TrimSuffix(target, ")")
		}
		if webHost(target) == "" {
			continue
		}
		pos := match[0] + strings.Index(line[match[0]:match[1]], target)
		out.WriteString(html.EscapeString(line[start:pos]))
		out.WriteString(chatLink(target, target))
		start = pos + len(target)
	}
	out.WriteString(html.EscapeString(line[start:]))
	return out.String()
}

func (m message) preview(sender string) (string, bool) {
	body := m.Payload.plain()
	if body == "" {
		body = html.UnescapeString(m.Snippet) + "\n[Preview only]"
	}
	body = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u200b", "", "\u00a0", " ").Replace(body)
	body = blankLines.ReplaceAllString(body, "\n\n")
	return compactOutlook(body, sender)
}

const previewLimit = 12000

func limitText(text string) string {
	if len(text) > previewLimit {
		return strings.ToValidUTF8(text[:previewLimit], "") + "…"
	}
	return text
}

func (m message) gmailURL(account string) string {
	return "https://mail.google.com/mail/u/?authuser=" + url.QueryEscape(account) + "#all/" + url.PathEscape(m.ThreadID)
}

func (m message) chatContent(account, sender string) *event.MessageEventContent {
	body, compact := m.preview(sender)
	body = inlineImage.ReplaceAllString(body, "[Image in Gmail]")
	body = limitText(body)
	gmailURL := m.gmailURL(account)
	label := "Open in Gmail"
	if compact {
		label += " · signature and earlier email"
	}
	from, subject := singleLine(m.header("From")), singleLine(m.header("Subject"))
	plain := strings.Split(body, "\n")
	rich := make([]string, len(plain))
	// Never pass email HTML through to Matrix or fetch a remote image.
	for i, line := range plain {
		if link := fileChip.FindStringSubmatch(strings.TrimSpace(line)); link != nil {
			if host := webHost(link[2]); host != "" {
				plain[i] = link[1] + " <" + link[2] + ">"
				rich[i] = chatLink(link[2], link[1]) + " (" + html.EscapeString(host) + ")"
				continue
			}
		}
		rich[i] = formatLine(line)
		if line == "[Image in Gmail]" {
			rich[i] = chatLink(gmailURL, "View inline image in Gmail")
		}
	}
	content := &event.MessageEventContent{
		MsgType:  event.MsgText,
		Mentions: &event.Mentions{},
		Body:     "From: " + from + "\n" + subject + "\n\n" + strings.Join(plain, "\n") + "\n\n" + label + ": " + gmailURL,
		Format:   event.FormatHTML,
		FormattedBody: "<strong>" + html.EscapeString(subject) + "</strong><br>" + html.EscapeString(from) + "<br><br>" +
			strings.Join(rich, "<br>") + "<br><br>" + chatLink(gmailURL, label),
	}
	// Leave room for encryption and Matrix metadata if escaping expands the text.
	if len(content.FormattedBody)+len(content.Body) > 32000 {
		content.Format, content.FormattedBody = "", ""
	}
	return content
}
