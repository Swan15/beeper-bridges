package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"net/textproto"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type gmail struct {
	http *http.Client
	base string
}
type apiError int

func (e apiError) Error() string { return fmt.Sprintf("Gmail returned HTTP %d", e) }

func (g gmail) request(ctx context.Context, path string, query url.Values, post any, result any) error {
	method := http.MethodGet
	var body io.Reader
	if post != nil {
		method = http.MethodPost
		data, err := json.Marshal(post)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+path+"?"+query.Encode(), body)
	if err != nil {
		return err
	}
	if post != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return errors.New("Gmail connection or authorization failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return apiError(resp.StatusCode)
	}
	if result == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(result)
}

type profile struct{ EmailAddress, HistoryID string }

func (g gmail) profile(ctx context.Context) (profile, error) {
	var p profile
	err := g.request(ctx, "profile", nil, nil, &p)
	if err == nil && (p.EmailAddress == "" || p.HistoryID == "") {
		err = errors.New("invalid Gmail profile")
	}
	return p, err
}

type part struct {
	MimeType, Filename string
	Headers            []struct{ Name, Value string }
	Body               partBody
	Parts              []part
}
type partBody struct {
	Data, AttachmentID string
	Size               int
}
type message struct {
	ID, ThreadID, InternalDate, Snippet string
	LabelIDs                            []string
	Payload                             part
}

func (m message) header(key string) string {
	for _, h := range m.Payload.Headers {
		if strings.EqualFold(key, h.Name) {
			if s, err := new(mime.WordDecoder).DecodeHeader(h.Value); err == nil {
				return s
			}
			return h.Value
		}
	}
	return ""
}

func (p part) plain() string {
	if p.Filename != "" || strings.HasPrefix(p.MimeType, "message/") {
		return ""
	}
	for _, h := range p.Headers {
		if strings.EqualFold(h.Name, "Content-Disposition") && strings.HasPrefix(strings.ToLower(h.Value), "attachment") {
			return ""
		}
	}
	if p.MimeType == "text/plain" {
		data, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(p.Body.Data, "="))
		if err == nil {
			return strings.TrimSpace(strings.ToValidUTF8(string(data), "�"))
		}
	}
	for _, sub := range p.Parts {
		if text := sub.plain(); text != "" {
			return text
		}
	}
	return ""
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
func (m message) received() time.Time {
	ms, _ := strconv.ParseInt(m.InternalDate, 10, 64)
	if ms <= 0 {
		return time.Now()
	}
	return time.UnixMilli(ms)
}
func (g gmail) get(ctx context.Context, id string) (message, error) {
	var m message
	err := g.request(ctx, "messages/"+url.PathEscape(id), url.Values{"format": {"full"}}, nil, &m)
	if err == nil && (m.ID != id || m.ThreadID == "") {
		err = errors.New("invalid Gmail message")
	}
	return m, err
}

type changes struct {
	HistoryID, NextPageToken string
	History                  []struct {
		MessagesAdded []struct{ Message message }
		LabelsAdded   []struct {
			Message  message
			LabelIDs []string
		}
	}
}

func (g gmail) recent(ctx context.Context, label string) ([]string, error) {
	var page struct{ Messages []struct{ ID string } }
	if err := g.request(ctx, "messages", url.Values{"labelIds": {label}, "maxResults": {"20"}}, nil, &page); err != nil {
		return nil, err
	}
	ids := make([]string, len(page.Messages))
	for i, m := range page.Messages {
		ids[len(ids)-1-i] = m.ID
	}
	return ids, nil
}

func (g gmail) history(ctx context.Context, cursor string) ([]string, string, error) {
	var ids []string
	q := url.Values{"startHistoryId": {cursor}, "historyTypes": {"messageAdded", "labelAdded"}}
	for {
		var page changes
		err := g.request(ctx, "history", q, nil, &page)
		if err != nil {
			return nil, "", err
		}
		for _, h := range page.History {
			for _, a := range h.MessagesAdded {
				labels := a.Message.LabelIDs
				if len(labels) == 0 || slices.Contains(labels, "INBOX") || slices.Contains(labels, "SENT") {
					ids = append(ids, a.Message.ID)
				}
			}
			for _, a := range h.LabelsAdded {
				if slices.Contains(a.LabelIDs, "SENT") {
					ids = append(ids, a.Message.ID)
				}
			}
		}
		if page.NextPageToken == "" {
			return ids, page.HistoryID, nil
		}
		q.Set("pageToken", page.NextPageToken)
	}
}

// Get only timestamps for ordering. Keeping a recovery window of full MIME
// bodies in memory would multiply the maximum message size by the batch size.
func (g gmail) chronological(ctx context.Context, ids []string) ([]string, error) {
	times := make(map[string]int64)
	var ordered []string
	for _, id := range ids {
		if _, exists := times[id]; exists {
			continue
		}
		var meta struct{ InternalDate string }
		err := g.request(ctx, "messages/"+url.PathEscape(id), url.Values{"format": {"metadata"}, "fields": {"internalDate"}}, nil, &meta)
		if errors.Is(err, apiError(404)) {
			continue
		}
		if err != nil {
			return nil, err
		}
		times[id], _ = strconv.ParseInt(meta.InternalDate, 10, 64)
		ordered = append(ordered, id)
	}
	slices.SortStableFunc(ordered, func(a, b string) int { return cmp.Compare(times[a], times[b]) })
	return ordered, nil
}

// Capture the cursor before reading the inbox to close the initial sync race.
// On an expired cursor, recover the same bounded window as a first login.
func (g gmail) syncMail(ctx context.Context, account, cursor string, recoverSent bool, deliver func(message) error) (string, error) {
	var ids []string
	var next string
	var err error
	if cursor != "" {
		ids, next, err = g.history(ctx, cursor)
		if errors.Is(err, apiError(404)) {
			cursor = ""
		} else if err != nil {
			return "", err
		}
	}
	if cursor == "" {
		p, err := g.profile(ctx)
		if err != nil {
			return "", err
		}
		if !strings.EqualFold(account, p.EmailAddress) {
			return "", errors.New("Gmail account has changed")
		}
		next = p.HistoryID
		ids, err = g.recent(ctx, "INBOX")
		if err != nil {
			return "", err
		}
	}
	if next == "" {
		return "", errors.New("missing Gmail history ID")
	}
	// Existing installations already advanced past sent mail. Replay a
	// bounded Sent window in conversation order, also on history expiry.
	if recoverSent || cursor == "" {
		sent, err := g.recent(ctx, "SENT")
		if err != nil {
			return "", err
		}
		if len(sent) > 0 {
			ids, err = g.chronological(ctx, append(ids, sent...))
			if err != nil {
				return "", err
			}
		}
	}
	seen := make(map[string]bool)
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		m, err := g.get(ctx, id)
		if errors.Is(err, apiError(404)) {
			continue
		}
		if err != nil {
			return "", err
		}
		if slices.Contains(m.LabelIDs, "DRAFT") || slices.Contains(m.LabelIDs, "TRASH") || slices.Contains(m.LabelIDs, "SPAM") {
			continue
		}
		if slices.Contains(m.LabelIDs, "SENT") {
			if !m.sentReply(account) {
				continue
			}
		} else if !slices.Contains(m.LabelIDs, "INBOX") {
			continue
		}
		if err = deliver(m); err != nil {
			return "", err
		}
	}
	return next, nil
}

var messageID = regexp.MustCompile(`^<[^<>\s]+@[^<>\s]+>$`)

func (cfg settings) replyBytes(account string, parent message, body string) ([]byte, error) {
	// Don't silently redirect a Beeper reply to a different Reply-To address.
	from, err := mail.ParseAddress(parent.header("From"))
	if err != nil || strings.EqualFold(from.Address, account) {
		return nil, errors.New("no unique external sender")
	}
	if target := parent.header("Reply-To"); target != "" {
		addr, err := mail.ParseAddress(target)
		if err != nil || !strings.EqualFold(addr.Address, from.Address) {
			return nil, errors.New("different Reply-To address, reply in Gmail")
		}
	}
	id := parent.header("Message-ID")
	subject := parent.header("Subject")
	if !messageID.MatchString(id) || strings.ContainsAny(subject+account+from.Address+cfg.SenderName, "\r\n\x00") {
		return nil, errors.New("invalid email headers")
	}
	sender := account
	if name := strings.TrimSpace(cfg.SenderName); name != "" {
		sender = (&mail.Address{Name: name, Address: account}).String()
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "From: %s\r\nTo: %s\r\nSubject: %s\r\nIn-Reply-To: %s\r\nReferences: %s\r\n", sender, (&mail.Address{Address: from.Address}).String(), mime.QEncoding.Encode("UTF-8", subject), id, id)
	buf.WriteString("MIME-Version: 1.0\r\n")
	if err := cfg.writeReplyBody(&buf, body); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeQuotedPrintable(dst io.Writer, text string) error {
	w := quotedprintable.NewWriter(dst)
	if _, err := io.WriteString(w, text); err != nil {
		return err
	}
	return w.Close()
}

func (cfg settings) writeReplyBody(buf *bytes.Buffer, body string) error {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	signature := strings.TrimSpace(strings.ReplaceAll(cfg.Signature, "\r\n", "\n"))
	rich := strings.TrimSpace(cfg.SignatureHTML)
	if rich != "" && signature == "" {
		return errors.New("set a plain text signature alongside signature_html")
	}
	plain := body
	if signature != "" {
		body = strings.TrimRight(body, "\n")
		if body == signature || strings.HasSuffix(body, "\n"+signature) {
			// A manually pasted signature is already part of the message.
			rich = ""
		} else {
			plain = body + "\n\n" + signature
		}
	}
	if rich == "" {
		buf.WriteString("Content-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		return writeQuotedPrintable(buf, plain)
	}
	// Only the owner's local signature can contain markup. Beeper input is text.
	formatted := `<div style="white-space:pre-wrap">` + strings.ReplaceAll(html.EscapeString(body), "\n", "<br>") + "</div><br>" + rich
	mw := multipart.NewWriter(buf)
	fmt.Fprintf(buf, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n", mw.Boundary())
	for _, part := range []struct{ kind, text string }{{"text/plain", plain}, {"text/html", formatted}} {
		dst, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.kind + "; charset=UTF-8"},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return err
		}
		if err := writeQuotedPrintable(dst, part.text); err != nil {
			return err
		}
	}
	return mw.Close()
}

func (g gmail) reply(ctx context.Context, cfg settings, account, thread, id, body string) (string, error) {
	parent, err := g.get(ctx, id)
	if err != nil {
		return "", err
	}
	if parent.ThreadID != thread || slices.Contains(parent.LabelIDs, "SENT") || slices.Contains(parent.LabelIDs, "DRAFT") {
		return "", errors.New("select a received email in this thread")
	}
	raw, err := cfg.replyBytes(account, parent, body)
	if err != nil {
		return "", err
	}
	var sent message
	err = g.request(ctx, "messages/send", nil, map[string]string{"threadId": thread, "raw": base64.RawURLEncoding.EncodeToString(raw)}, &sent)
	var code apiError
	if errors.As(err, &code) && code >= 400 && code < 500 && code != http.StatusRequestTimeout {
		return "", code
	}
	if err != nil || sent.ID == "" {
		return "", errors.New("delivery uncertain, check Gmail Sent before retrying")
	}
	return sent.ID, nil
}
