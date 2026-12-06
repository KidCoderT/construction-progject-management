package mail

import (
	"mime"
	"net/mail"
	"strings"
	"testing"
)

func TestViaName(t *testing.T) {
	tests := []struct{ actor, want string }{
		{"Raj", "Raj via Fieldline"},
		{"  Raj  ", "Raj via Fieldline"},
		{"", NameBrand},
		{"  ", NameBrand},
		{"Raj\r\nBcc: evil@example.test", "RajBcc: evil@example.test via Fieldline"},
	}
	for _, tt := range tests {
		if got := ViaName(tt.actor); got != tt.want {
			t.Errorf("ViaName(%q) = %q, want %q", tt.actor, got, tt.want)
		}
	}
}

func newTestMailer() *Mailer {
	return &Mailer{Host: "smtp.example.test", Port: 587, Account: "fieldlinehq@gmail.com", Password: "secret"}
}

func TestEnabled(t *testing.T) {
	if newTestMailer().Enabled() != true {
		t.Error("expected configured mailer to be enabled")
	}
	var nilMailer *Mailer
	if nilMailer.Enabled() {
		t.Error("nil mailer must not be enabled")
	}
	if (&Mailer{Account: "a@b.c"}).Enabled() {
		t.Error("mailer without a password must not be enabled")
	}
}

func TestBuildSetsDisplayNameButOneAddress(t *testing.T) {
	m := newTestMailer()
	_, data, err := m.build(Message{To: "crew@example.test", Subject: "Hi", Text: "Body", From: ViaName("Raj")})
	if err != nil {
		t.Fatal(err)
	}
	raw := string(data)
	from := header(t, raw, "From")
	addr, err := mail.ParseAddress(from)
	if err != nil {
		t.Fatalf("From header did not parse: %v (%q)", err, from)
	}
	if addr.Name != "Raj via Fieldline" {
		t.Errorf("display name = %q", addr.Name)
	}
	if addr.Address != "fieldlinehq@gmail.com" {
		t.Errorf("address = %q, want the shared mailbox", addr.Address)
	}
}

func TestBuildDefaultsToBrandName(t *testing.T) {
	m := newTestMailer()
	_, data, err := m.build(Message{To: "crew@example.test", Subject: "Hi", Text: "Body"})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := mail.ParseAddress(header(t, string(data), "From"))
	if err != nil {
		t.Fatal(err)
	}
	if addr.Name != NameBrand {
		t.Errorf("display name = %q, want %q", addr.Name, NameBrand)
	}
}

func TestBuildRejectsRecipientInjection(t *testing.T) {
	m := newTestMailer()
	if _, _, err := m.build(Message{To: "crew@example.test\r\nBcc: evil@example.test", Subject: "Hi"}); err == nil {
		t.Fatal("expected an error for an injected recipient")
	}
}

func TestBuildStripsSubjectCRLF(t *testing.T) {
	m := newTestMailer()
	_, data, err := m.build(Message{To: "crew@example.test", Subject: "Hello\r\nBcc: evil@example.test", Text: "Body"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "\r\nBcc:") {
		t.Error("subject header injection produced a Bcc header")
	}
	if got := header(t, string(data), "Subject"); got != "HelloBcc: evil@example.test" {
		t.Errorf("subject = %q", got)
	}
}

func TestEncodeSubjectNonASCII(t *testing.T) {
	got := encodeSubject("Café updates")
	dec, err := new(mime.WordDecoder).DecodeHeader(got)
	if err != nil || dec != "Café updates" {
		t.Errorf("decode(encode(%q)) = %q, %v", "Café updates", dec, err)
	}
}

func header(t *testing.T, raw, name string) string {
	t.Helper()
	for _, line := range strings.Split(raw, "\r\n") {
		if rest, ok := strings.CutPrefix(line, name+": "); ok {
			return rest
		}
	}
	t.Fatalf("header %s not found in %q", name, raw)
	return ""
}
