package main

import (
	"context"
	"errors"
	"net"
	"testing"
)

func TestReceivesMail(t *testing.T) {
	notFound := &net.DNSError{Err: "no such host", IsNotFound: true}
	timeout := &net.DNSError{Err: "i/o timeout", IsTimeout: true}
	mx := func(recs []*net.MX, err error) func(context.Context, string) ([]*net.MX, error) {
		return func(context.Context, string) ([]*net.MX, error) { return recs, err }
	}
	host := func(addrs []string, err error) func(context.Context, string) ([]string, error) {
		return func(context.Context, string) ([]string, error) { return addrs, err }
	}
	for _, c := range []struct {
		name       string
		lookupMX   func(context.Context, string) ([]*net.MX, error)
		lookupHost func(context.Context, string) ([]string, error)
		want       bool
	}{
		{"good MX", mx([]*net.MX{{Host: "mx.example.com."}}, nil), host(nil, errors.New("not called")), true},
		{"null MX", mx([]*net.MX{{Host: "."}}, nil), host([]string{"192.0.2.1"}, nil), false},
		{"no MX, has address", mx(nil, notFound), host([]string{"192.0.2.1"}, nil), true},
		{"no records", mx(nil, notFound), host(nil, notFound), false},
		{"MX lookup timeout", mx(nil, timeout), host(nil, notFound), true},
		{"host lookup timeout", mx(nil, notFound), host(nil, timeout), true},
	} {
		if got := receivesMail(context.Background(), "example.com", c.lookupMX, c.lookupHost); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
