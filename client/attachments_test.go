package client

import (
	"context"
	"strings"
	"testing"
)

// TestSendMessageAttachments (IMM-2220): WithAttachment and WithImage put
// attachments on the wire in order, for a new session and a follow-up, and
// a message's attachments decode from the answer.
func TestSendMessageAttachments(t *testing.T) {
	att := `"attachments":[{"url":"https://files.example/a.png","name":"a.png","media_type":"image/png","sniffed_media_type":"image/png","size_bytes":67}]`
	withAtt := func(n int, id, text string) string {
		b := messageBody(n, id, text, true)
		return b[:len(b)-1] + "," + att + "}"
	}
	f := &fakeServer{routes: map[string]route{
		"POST /api/v1/projects/" + testProject + "/sessions": {status: 201, body: `{"session":` + sessionBody("running") +
			`,"message":` + withAtt(1, "conv-"+testConv+"-1", "look") + `}`},
		"POST /api/v1/projects/" + testProject + "/sessions/" + testConv + "/messages": {status: 202, body: `{"message":` + withAtt(2, "p2", "and") + `}`},
	}}
	c := newTestClient(t, f)
	req, err := NewMessage().WithMessage("look").WithImage("https://files.example/a.png?sig=x").
		WithAttachment("https://files.example/logs.zip", "application/zip", "logs.zip").Build()
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.SendMessage(context.Background(), testProject, req)
	if err != nil {
		t.Fatal(err)
	}
	want := `"attachments":[{"url":"https://files.example/a.png?sig=x"},{"url":"https://files.example/logs.zip","media_type":"application/zip","name":"logs.zip"}]`
	if b := f.last().body; !strings.Contains(b, want) {
		t.Errorf("create body = %s, want %s", b, want)
	}
	if as := out.Message.Attachments; len(as) != 1 || as[0].MediaType != "image/png" || as[0].Name != "a.png" || as[0].SizeBytes != 67 {
		t.Errorf("message attachments = %+v", as)
	}
	req, err = NewMessage().ForSession(testConv).WithMessage("and").WithAttachment("https://files.example/b.pdf", "", "").Build()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SendMessage(context.Background(), testProject, req); err != nil {
		t.Fatal(err)
	}
	if b := f.last().body; b != `{"message":"and","attachments":[{"url":"https://files.example/b.pdf"}]}` {
		t.Errorf("follow-up body = %s", b)
	}
}
