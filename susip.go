// Portions of this file contain code derived from [caddy-geoip2]
// (https://github.com/zhangjiayin/caddy-geoip2), licensed under the Apache License,
// Version 2.0.
//
// Copyright 2026 zhangjiayin
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at:
//
//	http://www.apache.org/licenses/LICENSE-2.0
package susip

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/oschwald/maxminddb-golang"
)

func init() {
	caddy.RegisterModule(Middleware{})
	httpcaddyfile.RegisterHandlerDirective("susip", parseCaddyfile)
}

type Middleware struct {
	CountryDB              string   `json:"country_db,omitempty"`
	ASNDB                  string   `json:"asn_db,omitempty"`
	AnonymousDB            string   `json:"anonymous_db,omitempty"`
	AllowCountries         []string `json:"allow_countries,omitempty"`
	DislikedASNs           []uint32 `json:"disliked_asns,omitempty"`
	UnknownCountryDisliked *bool    `json:"unknown_country_disliked,omitempty"`

	countryReader          *maxminddb.Reader
	asnReader              *maxminddb.Reader
	anonymousReader        *maxminddb.Reader
	allowed                map[string]struct{}
	dislikedASNSet         map[uint32]struct{}
	unknownCountryDisliked bool
}

func (Middleware) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.susip",
		New: func() caddy.Module { return new(Middleware) },
	}
}

func (m *Middleware) Provision(_ caddy.Context) error {
	m.allowed = make(map[string]struct{}, len(m.AllowCountries))
	for _, code := range m.AllowCountries {
		code = strings.ToUpper(strings.TrimSpace(code))
		if len(code) != 2 {
			return fmt.Errorf("susip: invalid ISO country code %q", code)
		}
		m.allowed[code] = struct{}{}
	}

	m.dislikedASNSet = make(map[uint32]struct{}, len(m.DislikedASNs))
	for _, asn := range m.DislikedASNs {
		if asn == 0 {
			return errors.New("susip: ASN 0 is not valid in disliked_asns")
		}
		m.dislikedASNSet[asn] = struct{}{}
	}

	m.unknownCountryDisliked = true
	if m.UnknownCountryDisliked != nil {
		m.unknownCountryDisliked = *m.UnknownCountryDisliked
	}

	if m.CountryDB != "" {
		r, err := maxminddb.Open(m.CountryDB)
		if err != nil {
			return fmt.Errorf("susip: opening country database: %w", err)
		}
		if !isCountryDatabase(r.Metadata.DatabaseType) {
			_ = r.Close()
			return fmt.Errorf("susip: %q is not a supported country/city database (type %q)", m.CountryDB, r.Metadata.DatabaseType)
		}
		m.countryReader = r
	}

	if m.ASNDB != "" {
		r, err := maxminddb.Open(m.ASNDB)
		if err != nil {
			_ = m.closeReaders()
			return fmt.Errorf("susip: opening ASN database: %w", err)
		}
		if !isASNDatabase(r.Metadata.DatabaseType) {
			_ = r.Close()
			_ = m.closeReaders()
			return fmt.Errorf("susip: %q is not a supported ASN database (type %q)", m.ASNDB, r.Metadata.DatabaseType)
		}
		m.asnReader = r
	}

	if m.AnonymousDB != "" {
		r, err := maxminddb.Open(m.AnonymousDB)
		if err != nil {
			_ = m.closeReaders()
			return fmt.Errorf("susip: opening anonymous-IP database: %w", err)
		}
		if r.Metadata.DatabaseType != "GeoIP2-Anonymous-IP" {
			_ = r.Close()
			_ = m.closeReaders()
			return fmt.Errorf("susip: %q is not GeoIP2-Anonymous-IP (type %q)", m.AnonymousDB, r.Metadata.DatabaseType)
		}
		m.anonymousReader = r
	}

	if m.countryReader == nil && m.asnReader == nil && m.anonymousReader == nil {
		return errors.New("susip: configure at least country_db, asn_db, or anonymous_db")
	}
	if len(m.allowed) > 0 && m.countryReader == nil {
		return errors.New("susip: allow_countries requires country_db")
	}
	if len(m.dislikedASNSet) > 0 && m.asnReader == nil {
		return errors.New("susip: disliked_asns requires asn_db")
	}
	return nil
}

func (m *Middleware) Cleanup() error {
	return m.closeReaders()
}

func (m *Middleware) closeReaders() error {
	var errs []error
	if m.countryReader != nil {
		if err := m.countryReader.Close(); err != nil {
			errs = append(errs, err)
		}
		m.countryReader = nil
	}
	if m.asnReader != nil {
		if err := m.asnReader.Close(); err != nil {
			errs = append(errs, err)
		}
		m.asnReader = nil
	}
	if m.anonymousReader != nil {
		if err := m.anonymousReader.Close(); err != nil {
			errs = append(errs, err)
		}
		m.anonymousReader = nil
	}
	return errors.Join(errs...)
}

func (m *Middleware) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	repl := r.Context().Value(caddy.ReplacerCtxKey).(*caddy.Replacer)
	setDefaults(repl)

	clientIP, _ := caddyhttp.GetVar(r.Context(), caddyhttp.ClientIPVarKey).(string)
	ip := net.ParseIP(clientIP)
	if ip == nil {
		// invalid client IP is flagged as unknown_country
		caddy.Log().Named("susip").Error("missing or invalid client_ip; classifying as unknown")
	} else {
		repl.Set("susip.client_ip", clientIP)
	}

	countryCode := ""
	countryFound := false
	if m.countryReader != nil && ip != nil {
		var country countryRecord
		if err := m.countryReader.Lookup(ip, &country); err != nil {
			caddy.Log().Named("susip").Error("country lookup failed: " + err.Error())
		} else {
			countryCode = country.Country.ISOCode
			if countryCode == "" {
				countryCode = country.RegisteredCountry.ISOCode
			}
			countryCode = strings.ToUpper(countryCode)
			countryFound = countryCode != ""
			repl.Set("susip.country_code", countryCode)
			repl.Set("susip.country_found", countryFound)
		}
	}

	var asn asnRecord
	asnNetwork := ""
	if m.asnReader != nil && ip != nil {
		network, ok, err := m.asnReader.LookupNetwork(ip, &asn)
		if err != nil {
			caddy.Log().Named("susip").Error("ASN lookup failed: " + err.Error())
		} else if ok {
			if network != nil {
				asnNetwork = network.String()
			}
			repl.Set("susip.asn", strconv.FormatUint(uint64(asn.AutonomousSystemNumber), 10))
			repl.Set("susip.asn_org", asn.AutonomousSystemOrganization)
			repl.Set("susip.asn_network", asnNetwork)
			repl.Set("susip.asn_found", asn.AutonomousSystemNumber != 0)
		}
	}

	var anon anonymousRecord
	if m.anonymousReader != nil && ip != nil {
		if err := m.anonymousReader.Lookup(ip, &anon); err != nil {
			caddy.Log().Named("susip").Error("anonymous-IP lookup failed: " + err.Error())
		}
	}
	setAnonymous(repl, anon)

	_, isDislikedASN := m.dislikedASNSet[asn.AutonomousSystemNumber]
	repl.Set("susip.is_disliked_asn", isDislikedASN)

	susIP, susReasons := classifySusIP(isDislikedASN, asn.AutonomousSystemNumber, anon)
	repl.Set("susip.is_ip_sus", susIP)
	repl.Set("susip.sus_reason", strings.Join(susReasons, ","))

	countryAllowed, countryDisliked, countryReason := m.classifyCountry(countryCode, countryFound)
	repl.Set("susip.country_allowed", countryAllowed)
	repl.Set("susip.is_foreign", countryFound && !countryAllowed && len(m.allowed) > 0)

	reasons := make([]string, 0, 1+len(susReasons))
	if countryReason != "" {
		reasons = append(reasons, countryReason)
	}
	reasons = append(reasons, susReasons...)

	requiresAuth := countryDisliked || susIP
	repl.Set("susip.requires_auth", requiresAuth)
	repl.Set("susip.reason", strings.Join(reasons, ","))

	return next.ServeHTTP(w, r)
}

func (m *Middleware) classifyCountry(country string, found bool) (allowed bool, disliked bool, reason string) {
	if len(m.allowed) == 0 {
		return true, false, ""
	}
	if !found || country == "" {
		if m.unknownCountryDisliked {
			return false, true, "unknown_country"
		}
		return false, false, ""
	}
	if _, ok := m.allowed[country]; ok {
		return true, false, ""
	}
	return false, true, "foreign_country"
}

func classifySusIP(isDislikedASN bool, asn uint32, anon anonymousRecord) (bool, []string) {
	var reasons []string

	if isDislikedASN {
		reasons = append(reasons, "disliked_asn:"+strconv.FormatUint(uint64(asn), 10))
	}
	if anon.IsHostingProvider {
		reasons = append(reasons, "hosting_provider")
	}
	if anon.IsTorExitNode {
		reasons = append(reasons, "tor_exit")
	}
	if anon.IsAnonymousVPN {
		reasons = append(reasons, "anonymous_vpn")
	}
	if anon.IsPublicProxy {
		reasons = append(reasons, "public_proxy")
	}
	if anon.IsResidentialProxy {
		reasons = append(reasons, "residential_proxy")
	}
	if anon.IsAnonymous && !anon.IsAnonymousVPN && !anon.IsPublicProxy && !anon.IsResidentialProxy && !anon.IsTorExitNode {
		reasons = append(reasons, "anonymous")
	}

	return len(reasons) > 0, reasons
}

func setDefaults(repl *caddy.Replacer) {
	repl.Set("susip.client_ip", "")
	repl.Set("susip.country_code", "")
	repl.Set("susip.country_found", false)
	repl.Set("susip.country_allowed", false)
	repl.Set("susip.is_foreign", false)
	repl.Set("susip.asn", "")
	repl.Set("susip.asn_org", "")
	repl.Set("susip.asn_network", "")
	repl.Set("susip.asn_found", false)
	repl.Set("susip.is_disliked_asn", false)
	repl.Set("susip.is_anonymous", false)
	repl.Set("susip.is_anonymous_vpn", false)
	repl.Set("susip.is_hosting_provider", false)
	repl.Set("susip.is_public_proxy", false)
	repl.Set("susip.is_residential_proxy", false)
	repl.Set("susip.is_tor_exit_node", false)
	repl.Set("susip.is_proxy", false)
	repl.Set("susip.is_datacenter", false)
	repl.Set("susip.is_ip_sus", false)
	repl.Set("susip.sus_reason", "")
	repl.Set("susip.requires_auth", false)
	repl.Set("susip.reason", "")
}

func setAnonymous(repl *caddy.Replacer, a anonymousRecord) {
	repl.Set("susip.is_anonymous", a.IsAnonymous)
	repl.Set("susip.is_anonymous_vpn", a.IsAnonymousVPN)
	repl.Set("susip.is_hosting_provider", a.IsHostingProvider)
	repl.Set("susip.is_public_proxy", a.IsPublicProxy)
	repl.Set("susip.is_residential_proxy", a.IsResidentialProxy)
	repl.Set("susip.is_tor_exit_node", a.IsTorExitNode)
	repl.Set("susip.is_proxy", a.IsAnonymous || a.IsAnonymousVPN || a.IsPublicProxy || a.IsResidentialProxy || a.IsTorExitNode)
	repl.Set("susip.is_datacenter", a.IsHostingProvider)
}

type countryRecord struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
	RegisteredCountry struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"registered_country"`
}

type asnRecord struct {
	AutonomousSystemNumber       uint32 `maxminddb:"autonomous_system_number"`
	AutonomousSystemOrganization string `maxminddb:"autonomous_system_organization"`
}

type anonymousRecord struct {
	IsAnonymous        bool `maxminddb:"is_anonymous"`
	IsAnonymousVPN     bool `maxminddb:"is_anonymous_vpn"`
	IsHostingProvider  bool `maxminddb:"is_hosting_provider"`
	IsPublicProxy      bool `maxminddb:"is_public_proxy"`
	IsResidentialProxy bool `maxminddb:"is_residential_proxy"`
	IsTorExitNode      bool `maxminddb:"is_tor_exit_node"`
}

func isCountryDatabase(t string) bool {
	switch t {
	case "GeoLite2-Country", "GeoIP2-Country",
		"GeoLite2-City", "GeoIP2-City",
		"GeoIP2-City-Africa", "GeoIP2-City-Asia-Pacific",
		"GeoIP2-City-Europe", "GeoIP2-City-North-America",
		"GeoIP2-City-South-America", "GeoIP2-Precision-City",
		"GeoIP2-Enterprise",
		"DBIP-Country", "DBIP-Country-Lite", "DBIP-City-Lite",
		"DBIP-Location (compat=City)", "DBIP-Location-ISP (compat=Enterprise)":
		return true
	default:
		return false
	}
}

func isASNDatabase(t string) bool {
	switch t {
	case "GeoLite2-ASN", "GeoIP2-ASN":
		return true
	default:
		return false
	}
}

func parseASN(raw string) (uint32, error) {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(strings.ToUpper(raw), "AS")
	if raw == "" {
		return 0, errors.New("empty ASN")
	}
	n, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || n == 0 {
		if err == nil {
			err = errors.New("ASN must be greater than zero")
		}
		return 0, err
	}
	return uint32(n), nil
}

func parseCaddyfile(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	m := new(Middleware)
	if err := m.UnmarshalCaddyfile(h.Dispenser); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Middleware) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	for d.Next() {
		if d.NextArg() {
			return d.ArgErr()
		}
		nesting := d.Nesting()
		for d.NextBlock(nesting) {
			switch d.Val() {
			case "country_db":
				if !d.Args(&m.CountryDB) {
					return d.ArgErr()
				}
			case "asn_db":
				if !d.Args(&m.ASNDB) {
					return d.ArgErr()
				}
			case "anonymous_db":
				if !d.Args(&m.AnonymousDB) {
					return d.ArgErr()
				}
			case "allow_countries":
				if !d.NextArg() {
					return d.ArgErr()
				}
				m.AllowCountries = append(m.AllowCountries, d.Val())
				for d.NextArg() {
					m.AllowCountries = append(m.AllowCountries, d.Val())
				}
			case "unknown_country_disliked":
				var raw string
				if !d.Args(&raw) {
					return d.ArgErr()
				}
				v, err := strconv.ParseBool(raw)
				if err != nil {
					return d.Errf("unknown_country_disliked must be true or false: %v", err)
				}
				m.UnknownCountryDisliked = &v
			case "disliked_asns":
				dislikedNesting := d.Nesting()
				if d.NextArg() {
					return d.Errf("disliked_asns takes a block, not inline arguments")
				}
				for d.NextBlock(dislikedNesting) {
					asn, err := parseASN(d.Val())
					if err != nil {
						return d.Errf("invalid disliked ASN %q: %v", d.Val(), err)
					}
					m.DislikedASNs = append(m.DislikedASNs, asn)
				}
			default:
				return d.Errf("unknown susip option %q", d.Val())
			}
		}
	}
	return nil
}

var (
	_ caddy.Module                = (*Middleware)(nil)
	_ caddy.Provisioner           = (*Middleware)(nil)
	_ caddy.CleanerUpper          = (*Middleware)(nil)
	_ caddyhttp.MiddlewareHandler = (*Middleware)(nil)
	_ caddyfile.Unmarshaler       = (*Middleware)(nil)
)
