package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
	b "maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const (
	maxImages     = 6
	maxImageBytes = 8 << 20
)

func (p part) header(name string) string {
	for _, h := range p.Headers {
		if strings.EqualFold(h.Name, name) {
			return strings.TrimSpace(h.Value)
		}
	}
	return ""
}

func (p part) disposition() string {
	value, _, _ := strings.Cut(p.header("Content-Disposition"), ";")
	return strings.ToLower(strings.TrimSpace(value))
}

// Use HTML only to classify local images. The first occurrence tells us
// whether a plain-text CID belongs to the body or a marked footer.
func htmlImageIDs(encoded string, refs map[string]bool) {
	if len(encoded) > 2<<20 {
		return
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil {
		return
	}
	z := html.NewTokenizer(bytes.NewReader(raw))
	footer := false
	seen := make(map[string]bool)
	for {
		switch z.Next() {
		case html.ErrorToken:
			return
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			if tok.Data == "blockquote" {
				footer = true
			}
			var src string
			for _, a := range tok.Attr {
				switch a.Key {
				case "class", "id":
					for _, field := range strings.Fields(strings.ToLower(a.Val)) {
						switch field {
						case "gmail_signature", "gmail_quote", "appendonsend", "divrplyfwdmsg", "signature", "moz-signature":
							footer = true
						}
					}
				case "src":
					src = a.Val
				}
			}
			if tok.Data == "img" && len(src) > 4 && strings.EqualFold(src[:4], "cid:") && !seen[src[4:]] {
				cid := src[4:]
				seen[cid] = true
				refs[cid] = !footer
			}
		}
	}
}

func (m message) images(sender string) []part {
	var candidates []part
	var markup string
	var walk func(part)
	walk = func(p part) {
		attached := p.disposition() == "attachment"
		switch p.MimeType {
		case "multipart/related", "multipart/mixed", "multipart/alternative":
			if !attached && p.Filename == "" {
				for _, child := range p.Parts {
					walk(child)
				}
			}
		case "text/html":
			if !attached && p.Filename == "" && markup == "" {
				markup = p.Body.Data
			}
		case "image/png", "image/jpeg", "image/gif":
			if p.Body.Size <= maxImageBytes && p.Body.Size >= 0 {
				candidates = append(candidates, p)
			}
		}
	}
	walk(m.Payload)
	if len(candidates) == 0 {
		return nil
	}
	body, _ := m.preview(sender)
	refs := make(map[string]bool)
	for _, marker := range inlineImage.FindAllString(body, -1) {
		refs[marker[5:len(marker)-1]] = true
	}
	htmlImageIDs(markup, refs)
	var selected []part
	for _, p := range candidates {
		cid := strings.Trim(p.header("Content-ID"), "<>")
		disposition := p.disposition()
		if bodyImage, known := refs[cid]; known {
			if !bodyImage {
				continue
			}
			refs[cid] = false
		} else if disposition != "attachment" && !(cid == "" && disposition == "" && p.Filename != "") {
			continue
		}
		selected = append(selected, p)
		if len(selected) == maxImages {
			break
		}
	}
	return selected
}

func (g gmail) imageData(ctx context.Context, msg networkid.MessageID, p part) ([]byte, *event.FileInfo, error) {
	body := p.Body
	if body.AttachmentID != "" {
		path := "messages/" + url.PathEscape(string(msg)) + "/attachments/" + url.PathEscape(body.AttachmentID)
		if err := g.request(ctx, path, nil, nil, &body); err != nil {
			return nil, nil, err
		}
	}
	invalid := errors.New("invalid or oversized email image")
	if len(body.Data) > base64.URLEncoding.EncodedLen(maxImageBytes) {
		return nil, nil, invalid
	}
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(body.Data, "="))
	if err != nil || len(data) > maxImageBytes || (body.Size > 0 && len(data) != body.Size) {
		return nil, nil, invalid
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || "image/"+format != p.MimeType || cfg.Width < 2 || cfg.Height < 2 || cfg.Width > 25000000/cfg.Height {
		return nil, nil, invalid
	}
	return data, &event.FileInfo{MimeType: p.MimeType, Width: cfg.Width, Height: cfg.Height, Size: len(data)}, nil
}

// Attach only to an already persisted text event. Each native image has its
// own part ID under that Gmail message, so replying uses the original email.
func (c *client) addImages(ctx context.Context, incoming *incomingEmail, images []part, target id.EventID) error {
	if len(images) == 0 {
		return errors.New("no supported images")
	}
	edit := &simplevent.Message[[]part]{
		EventMeta:     simplevent.EventMeta{Type: b.RemoteEventEdit, PortalKey: incoming.PortalKey, Sender: incoming.Sender, Timestamp: incoming.Timestamp},
		TargetMessage: incoming.ID, Data: images,
		ConvertEditFunc: func(portalCtx context.Context, portal *b.Portal, intent b.MatrixAPI, existing []*database.Message, parts []part) (*b.ConvertedEdit, error) {
			if len(existing) != 1 || portal.MXID == "" || portal.PortalKey != incoming.PortalKey {
				return nil, b.ErrIgnoringRemoteEvent
			}
			text := existing[0]
			if text.PartID != "" || text.ID != incoming.ID || text.Room != incoming.PortalKey || text.SenderID != incoming.author.ID || text.MXID == "" || text.HasFakeMXID() || (target != "" && text.MXID != target) {
				return nil, b.ErrIgnoringRemoteEvent
			}
			uploadCtx, cancel := context.WithTimeout(portalCtx, 45*time.Second)
			defer cancel()
			stop := context.AfterFunc(ctx, cancel)
			defer stop()
			added := &b.ConvertedMessage{}
			for i, p := range parts {
				data, info, err := c.gmail.imageData(uploadCtx, text.ID, p)
				if err != nil {
					continue
				}
				name := fmt.Sprintf("image-%02d.%s", i+1, strings.TrimPrefix(p.MimeType, "image/"))
				// Bridge startup requires encryption. A non-empty room makes
				// mautrix encrypt the bytes and hide the name before upload.
				_, file, err := intent.UploadMedia(uploadCtx, portal.MXID, data, name, p.MimeType)
				if err != nil || file == nil || file.URL == "" {
					continue
				}
				content := &event.MessageEventContent{MsgType: event.MsgImage, Body: name, File: file, Info: info, Mentions: &event.Mentions{}}
				added.Parts = append(added.Parts, &b.ConvertedMessagePart{ID: networkid.PartID(name), Type: event.EventMessage, Content: content})
			}
			if len(added.Parts) == 0 {
				return nil, b.ErrIgnoringRemoteEvent
			}
			return &b.ConvertedEdit{AddedParts: added}, nil
		},
	}
	result := c.login.QueueRemoteEvent(edit)
	if !result.Success || result.Queued || result.Ignored {
		return errors.New("image delivery not confirmed")
	}
	return nil
}
