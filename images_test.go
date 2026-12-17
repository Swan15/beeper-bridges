package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func tinyPNG(t *testing.T, width, height int) string {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(data.Bytes())
}

func (i *localIntent) UploadMedia(_ context.Context, room id.RoomID, data []byte, name, mime string) (id.ContentURIString, *event.EncryptedFileInfo, error) {
	i.matrix.uploads = append(i.matrix.uploads, room)
	return "", &event.EncryptedFileInfo{URL: "mxc://test.local/photo"}, nil
}

func TestInboxInlineImage(t *testing.T) {
	c, matrix := runtimeClient(t)
	var m message
	if err := json.Unmarshal([]byte(sample), &m); err != nil {
		t.Fatal(err)
	}
	m.Payload.Parts[1].Parts[0].Body.Data = base64.RawURLEncoding.EncodeToString([]byte("See this:\n[cid:chart]\n[cid:chart]"))
	var parts []part
	if err := json.Unmarshal([]byte(`[
		{"mimeType":"image/png","filename":"logo.png","headers":[{"name":"Content-ID","value":"<logo>"},{"name":"Content-Disposition","value":"inline"}],"body":{"attachmentId":"logo"}},
		{"mimeType":"image/png","filename":"screen.png","headers":[{"name":"Content-ID","value":"<chart>"},{"name":"Content-Disposition","value":"inline"}],"body":{"attachmentId":"chart"}}
	]`), &parts); err != nil {
		t.Fatal(err)
	}
	m.Payload.Parts = append(m.Payload.Parts, parts...)
	data := tinyPNG(t, 200, 100)
	c.gmail = mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected write")
		}
		switch r.URL.Path {
		case "/profile":
			fmt.Fprint(w, profileJSON)
		case "/messages":
			fmt.Fprint(w, `{"messages":[{"id":"a1"}]}`)
		case "/messages/a1":
			json.NewEncoder(w).Encode(m)
		case "/messages/a1/attachments/chart":
			json.NewEncoder(w).Encode(map[string]string{"data": data})
		default:
			t.Error("unexpected fetch", r.URL.Path)
			http.Error(w, "unexpected", 400)
		}
	})
	if err := c.sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(matrix.images) != 1 || len(matrix.uploads) != 1 || matrix.uploads[0] != "!room1:test.local" {
		t.Fatal("expected one room-bound image", len(matrix.images), matrix.uploads)
	}
	img := matrix.images[0]
	if img.File == nil || img.File.URL == "" || img.URL != "" || img.Info.Width != 200 || img.Info.Height != 100 || img.Info.MimeType != "image/png" {
		t.Fatal("wrong encrypted image content")
	}
	c.login.Metadata.(*checkpoint).History = ""
	if err := c.sync(t.Context()); err != nil || len(matrix.uploads) != 1 || len(matrix.sends) != 2 {
		t.Fatal("duplicate delivery", err, len(matrix.uploads), matrix.sends)
	}
	c.maintenance = "reformat"
	if err := c.reformatOne(c.login.Bridge, "$a1"); err != nil {
		t.Fatal("could not edit text alongside an image", err)
	}
	row, err := c.login.Bridge.DB.Message.GetPartByMXID(t.Context(), "$a1image-01.png")
	if err != nil || row == nil || row.EditCount != 0 || len(matrix.edits) != 1 || matrix.edits[0] != "$a1" || len(matrix.uploads) != 1 {
		t.Fatal("edit did not preserve the original picture", err)
	}
}

func TestImageSelection(t *testing.T) {
	var m message
	if err := json.Unmarshal([]byte(`{"payload":{"mimeType":"multipart/mixed","parts":[
		{"mimeType":"text/html","body":{}},
		{"mimeType":"image/jpeg","filename":"pic.jpg","headers":[{"name":"Content-ID","value":"<pic>"}]},
		{"mimeType":"image/png","filename":"signature.png","headers":[{"name":"Content-ID","value":"<logo>"}]},
		{"mimeType":"image/png","filename":"attached.png","headers":[{"name":"Content-Disposition","value":"attachment; filename=attached.png"}]},
		{"mimeType":"image/svg+xml","filename":"script.svg"},
		{"mimeType":"image/gif","filename":"huge.gif","body":{"size":9000000}},
		{"mimeType":"message/rfc822","parts":[{"mimeType":"image/png","filename":"forwarded.png"}]}
	]}}`), &m); err != nil {
		t.Fatal(err)
	}
	m.Payload.Parts[0].Body.Data = base64.RawURLEncoding.EncodeToString([]byte(`<img src="https://external.example/tracker"><img src="cid:pic"><div class="gmail_signature"><img src="cid:logo"></div>`))
	got := m.images("Sam")
	if len(got) != 2 || got[0].Filename != "pic.jpg" || got[1].Filename != "attached.png" {
		t.Fatal("wrong image selection", got)
	}
	m.Payload.Parts = append(m.Payload.Parts, part{MimeType: "text/plain", Body: partBody{Data: base64.RawURLEncoding.EncodeToString([]byte("Hi\n[cid:logo]"))}})
	got = m.images("Sam")
	if len(got) != 2 || got[0].Filename != "pic.jpg" || got[1].Filename != "attached.png" {
		t.Fatal("plain-text logo displaced an HTML body image", got)
	}
	for i := 0; i < 10; i++ {
		m.Payload.Parts = append(m.Payload.Parts, part{MimeType: "image/jpeg", Filename: fmt.Sprintf("%d.jpg", i)})
	}
	if len(m.images("Sam")) != maxImages {
		t.Fatal("image count unbounded")
	}
}

func TestRejectBadImage(t *testing.T) {
	for _, p := range []part{
		{MimeType: "image/png", Body: partBody{Data: "not!base64"}},
		{MimeType: "image/png", Body: partBody{Data: tinyPNG(t, 1, 1)}},
		{MimeType: "image/jpeg", Body: partBody{Data: tinyPNG(t, 50, 50)}},
		{MimeType: "image/png", Body: partBody{Data: tinyPNG(t, 20, 10), Size: 10}},
	} {
		if _, _, err := (gmail{}).imageData(t.Context(), "a1", p); err == nil {
			t.Fatal("accepted invalid image")
		}
	}
}

func TestAddImagesToPreviouslyEditedMail(t *testing.T) {
	c, matrix := runtimeClient(t)
	ctx := t.Context()
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	c.maintenance = "reformat"
	if err := c.reformatOne(c.login.Bridge, "$a1"); err != nil {
		t.Fatal(err)
	}
	var m message
	if err := json.Unmarshal([]byte(sample), &m); err != nil {
		t.Fatal(err)
	}
	m.Payload.Parts = append(m.Payload.Parts, part{MimeType: "image/png", Filename: "photo.png", Body: partBody{Data: tinyPNG(t, 70, 100)}})
	c.gmail = mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected Gmail write")
		}
		switch r.URL.Path {
		case "/profile":
			fmt.Fprint(w, profileJSON)
		case "/messages/a1":
			json.NewEncoder(w).Encode(m)
		default:
			t.Error("unexpected request", r.URL.Path)
		}
	})
	c.maintenance = "add-images"
	if err := c.reformatOne(c.login.Bridge, "$a1"); err != nil {
		t.Fatal(err)
	}
	if err := c.reformatOne(c.login.Bridge, "$a1"); err == nil {
		t.Fatal("replayed image import")
	}
	if len(matrix.edits) != 1 || len(matrix.images) != 1 || len(matrix.uploads) != 1 || len(matrix.rooms) != 2 || c.login.Metadata.(*checkpoint).History != "42" {
		t.Fatal("affected other messages, rooms or checkpoint")
	}
	parts, err := c.login.Bridge.DB.Message.GetAllPartsByID(ctx, c.login.ID, "a1")
	if err != nil || len(parts) != 2 {
		t.Fatal("image was not linked to the email", err)
	}
}

func TestMediaFailureLeavesText(t *testing.T) {
	c, matrix := runtimeClient(t)
	var m message
	if err := json.Unmarshal([]byte(sample), &m); err != nil {
		t.Fatal(err)
	}
	m.Payload.Parts = append(m.Payload.Parts, part{MimeType: "image/png", Filename: "photo.png", Body: partBody{AttachmentID: "gone"}})
	c.gmail = mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/profile":
			fmt.Fprint(w, profileJSON)
		case "/messages":
			fmt.Fprint(w, `{"messages":[{"id":"a1"}]}`)
		case "/messages/a1":
			json.NewEncoder(w).Encode(m)
		case "/messages/a1/attachments/gone":
			http.Error(w, "gone", 404)
		default:
			t.Error(r.URL)
		}
	})
	if err := c.sync(t.Context()); err != nil || len(matrix.sends) != 1 || len(matrix.images) != 0 || c.login.Metadata.(*checkpoint).History != "42" {
		t.Fatal("failed image blocked inbox or lost text", err)
	}
}
