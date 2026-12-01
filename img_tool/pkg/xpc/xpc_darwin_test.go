//go:build darwin

package xpc

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func TestDictionaryRoundTrip(t *testing.T) {
	d, err := NewDictionary()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	payload := []byte{0, 1, 2, 0xff, 0}
	for _, err := range []error{
		d.SetString("s", "héllo wörld"),
		d.SetData("d", payload),
		d.SetData("empty", nil),
		d.SetBool("t", true),
		d.SetBool("f", false),
		d.SetInt64("i", -42),
		d.SetUint64("u", 1<<63+7),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	if got, ok := d.String("s"); !ok || got != "héllo wörld" {
		t.Errorf("String(s) = %q, %v", got, ok)
	}
	if got, ok := d.Data("d"); !ok || !bytes.Equal(got, payload) {
		t.Errorf("Data(d) = %v, %v", got, ok)
	}
	// libxpc hands back NULL for zero-length data, indistinguishable from absent.
	if got, _ := d.Data("empty"); len(got) != 0 {
		t.Errorf("Data(empty) = %v", got)
	}
	if !d.Bool("t") || d.Bool("f") || d.Bool("missing") {
		t.Errorf("Bool: t=%v f=%v missing=%v", d.Bool("t"), d.Bool("f"), d.Bool("missing"))
	}
	if got := d.Int64("i"); got != -42 {
		t.Errorf("Int64(i) = %d", got)
	}
	if got := d.Uint64("u"); got != 1<<63+7 {
		t.Errorf("Uint64(u) = %d", got)
	}
	// Type mismatches and absent keys read as absent.
	if _, ok := d.String("d"); ok {
		t.Error("String(d) reported a data value as a string")
	}
	if _, ok := d.Data("missing"); ok {
		t.Error("Data(missing) reported present")
	}
	if err := d.SetString("k", "nul\x00inside"); err == nil {
		t.Error("SetString accepted a value containing NUL")
	}
}

func TestSendToUnknownServiceIsConnectionError(t *testing.T) {
	conn, err := Dial("com.github.bazel-contrib.rules-img.xpc-test.does-not-exist")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	msg, err := NewDictionary()
	if err != nil {
		t.Fatal(err)
	}
	defer msg.Close()
	if err := msg.SetString("route", "ping"); err != nil {
		t.Fatal(err)
	}

	// Twice: the connection, and its no-op event handler, survive an error.
	for range 2 {
		reply, err := conn.Send(context.Background(), msg)
		if reply != nil {
			reply.Close()
		}
		var connErr *ConnectionError
		if !errors.As(err, &connErr) {
			t.Fatalf("Send() error = %v, want *ConnectionError", err)
		}
		if connErr.Description == "" {
			t.Error("ConnectionError has no description")
		}
	}
}

func TestSendAfterClose(t *testing.T) {
	conn, err := Dial("com.github.bazel-contrib.rules-img.xpc-test.does-not-exist")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := NewDictionary()
	if err != nil {
		t.Fatal(err)
	}
	defer msg.Close()
	conn.Close()
	conn.Close() // idempotent
	if _, err := conn.Send(context.Background(), msg); err == nil {
		t.Fatal("Send on a closed connection succeeded")
	}
}
