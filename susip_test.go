package susip

import (
	"reflect"
	"testing"

	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
)

func TestClassifyCountry(t *testing.T) {
	m := &Middleware{
		allowed:                map[string]struct{}{"US": {}},
		unknownCountryDisliked: true,
	}

	tests := []struct {
		name         string
		country      string
		found        bool
		wantAllowed  bool
		wantDisliked bool
		wantReason   string
	}{
		{name: "US", country: "US", found: true, wantAllowed: true},
		{name: "foreign", country: "DE", found: true, wantDisliked: true, wantReason: "foreign_country"},
		{name: "unknown", wantDisliked: true, wantReason: "unknown_country"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			allowed, disliked, reason := m.classifyCountry(tt.country, tt.found)
			if allowed != tt.wantAllowed || disliked != tt.wantDisliked || reason != tt.wantReason {
				t.Fatalf("classifyCountry() = (%v, %v, %q), want (%v, %v, %q)", allowed, disliked, reason, tt.wantAllowed, tt.wantDisliked, tt.wantReason)
			}
		})
	}
}

func TestClassifySusIP(t *testing.T) {
	tests := []struct {
		name        string
		dislikedASN bool
		asn         uint32
		anon        anonymousRecord
		wantSus     bool
		wantReason  []string
	}{
		{name: "clean", asn: 7922},
		{name: "disliked ASN", dislikedASN: true, asn: 16276, wantSus: true, wantReason: []string{"disliked_asn:16276"}},
		{name: "hosting provider", asn: 13335, anon: anonymousRecord{IsHostingProvider: true}, wantSus: true, wantReason: []string{"hosting_provider"}},
		{name: "vpn", anon: anonymousRecord{IsAnonymous: true, IsAnonymousVPN: true}, wantSus: true, wantReason: []string{"anonymous_vpn"}},
		{name: "tor", anon: anonymousRecord{IsAnonymous: true, IsTorExitNode: true}, wantSus: true, wantReason: []string{"tor_exit"}},
		{name: "multiple", dislikedASN: true, asn: 24940, anon: anonymousRecord{IsHostingProvider: true, IsPublicProxy: true}, wantSus: true, wantReason: []string{"disliked_asn:24940", "hosting_provider", "public_proxy"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sus, reasons := classifySusIP(tt.dislikedASN, tt.asn, tt.anon)
			if sus != tt.wantSus || !reflect.DeepEqual(reasons, tt.wantReason) {
				t.Fatalf("classifySusIP() = (%v, %#v), want (%v, %#v)", sus, reasons, tt.wantSus, tt.wantReason)
			}
		})
	}
}

func TestParseASN(t *testing.T) {
	tests := []struct {
		input string
		want  uint32
		bad   bool
	}{
		{input: "16276", want: 16276},
		{input: "AS24940", want: 24940},
		{input: "as14061", want: 14061},
		{input: "0", bad: true},
		{input: "ASnope", bad: true},
	}

	for _, tt := range tests {
		got, err := parseASN(tt.input)
		if tt.bad {
			if err == nil {
				t.Fatalf("parseASN(%q) unexpectedly succeeded with %d", tt.input, got)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Fatalf("parseASN(%q) = (%d, %v), want (%d, nil)", tt.input, got, err, tt.want)
		}
	}
}

func TestUnmarshalCaddyfileDislikedASNs(t *testing.T) {
	d := caddyfile.NewTestDispenser(`susip {
		country_db /tmp/GeoLite2-Country.mmdb
		asn_db /tmp/GeoLite2-ASN.mmdb
		allow_countries US
		disliked_asns {
			16276
			AS24940
		}
	}`)

	var m Middleware
	if err := m.UnmarshalCaddyfile(d); err != nil {
		t.Fatalf("UnmarshalCaddyfile() error: %v", err)
	}
	if !reflect.DeepEqual(m.DislikedASNs, []uint32{16276, 24940}) {
		t.Fatalf("DislikedASNs = %#v, want %#v", m.DislikedASNs, []uint32{16276, 24940})
	}
	if !reflect.DeepEqual(m.AllowCountries, []string{"US"}) {
		t.Fatalf("AllowCountries = %#v, want [US]", m.AllowCountries)
	}
}
