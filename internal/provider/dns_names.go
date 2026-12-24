// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// dnsRecordTypes are the types that the API takes.
var dnsRecordTypes = []string{"A", "AAAA", "CNAME", "TXT", "MX", "NS", "SRV", "CAA", "NAPTR", "SSHFP", "TLSA"}

// recordFQDN returns the full name of a record without a dot at the end. A
// name in the zone is taken as the full one, any other as relative to it.
func recordFQDN(name, zone string) (string, error) {
	n := strings.ToLower(name)
	full := strings.HasSuffix(n, ".")
	n = strings.TrimSuffix(n, ".")

	switch {
	case n == "@" || n == zone:
		return zone, nil
	case strings.HasSuffix(n, "."+zone):
		return n, nil
	case full:
		return "", fmt.Errorf("the name %s is not in the zone %s", name, zone)
	}
	return n + "." + zone, nil
}

// relativeName returns a full name as the API stores it.
func relativeName(fqdn, zone string) string {
	if fqdn == zone {
		return "@"
	}
	return strings.TrimSuffix(fqdn, "."+zone)
}

// apiFQDN returns the full name of a record of the API, whose names are
// always relative to the zone.
func apiFQDN(name, zone string) string {
	n := strings.TrimSuffix(strings.ToLower(name), ".")
	if n == "" || n == "@" {
		return zone
	}
	return n + "." + zone
}

// apiRecord returns the value of a record in the form that the nameserver
// takes: names in full with a dot at the end, texts in quotes where needed.
func apiRecord(recordType, value string) (string, error) {
	fields := strings.Fields(value)

	switch recordType {
	case "A", "AAAA":
		address, err := netip.ParseAddr(strings.TrimSpace(value))
		if err != nil || address.Zone() != "" || address.Is4() != (recordType == "A") || address.Is4In6() {
			return "", fmt.Errorf("%q is no address for a record of the type %s", value, recordType)
		}
		return address.String(), nil

	case "CNAME", "NS":
		return withTarget(value, fields, 0, "target.example.com")
	case "MX":
		return withTarget(value, fields, 1, "10 mail.example.com")
	case "SRV":
		return withTarget(value, fields, 3, "10 5 443 server.example.com")

	case "TXT":
		content, err := txtContent(value)
		if err != nil {
			return "", err
		}
		return txtRecord(content), nil

	case "CAA":
		if len(fields) < 3 {
			return "", fmt.Errorf("%q is no CAA record, it needs the form '0 issue \"ca.example.com\"'", value)
		}
		if err := number(fields[0], 255); err != nil {
			return "", fmt.Errorf("%q is no CAA record: %w", value, err)
		}
		content, err := txtContent(strings.Join(fields[2:], " "))
		if err != nil {
			return "", err
		}
		return fields[0] + " " + strings.ToLower(fields[1]) + " " + quote(content), nil

	case "SSHFP", "TLSA":
		return strings.ToLower(strings.Join(fields, " ")), nil
	}

	if len(fields) == 0 {
		return "", errors.New("a record can not be empty")
	}
	return strings.TrimSpace(value), nil
}

// recordKey is equal for values that mean the same.
func recordKey(recordType, value string) string {
	normalized, err := apiRecord(recordType, value)
	if err != nil {
		return value
	}
	if recordType == "TXT" {
		content, err := txtContent(normalized)
		if err != nil {
			return value
		}
		return content
	}
	return normalized
}

func recordKeys(recordType string, values []string) []string {
	keys := make([]string, 0, len(values))
	for _, value := range values {
		keys = append(keys, recordKey(recordType, value))
	}
	slices.Sort(keys)
	return keys
}

func number(field string, highest uint64) error {
	n, err := strconv.ParseUint(field, 10, 32)
	if err != nil || n > highest {
		return fmt.Errorf("%q is no number from 0 to %d", field, highest)
	}
	return nil
}

// withTarget normalizes numbers followed by a name.
func withTarget(value string, fields []string, numbers int, example string) (string, error) {
	if len(fields) != numbers+1 {
		return "", fmt.Errorf("%q does not have the form %q", value, example)
	}
	for _, field := range fields[:numbers] {
		if err := number(field, 65535); err != nil {
			return "", fmt.Errorf("%q does not have the form %q: %w", value, example, err)
		}
	}
	target := strings.ToLower(fields[numbers])
	if !strings.Contains(target, ".") {
		return "", fmt.Errorf("%q needs the full name of its target, as in %q", value, example)
	}
	if !strings.HasSuffix(target, ".") {
		target += "."
	}
	return strings.Join(append(slices.Clone(fields[:numbers]), target), " "), nil
}

// txtContent returns the text of a value, which is either the plain text or
// one or more strings in quotes.
func txtContent(value string) (string, error) {
	rest := strings.TrimSpace(value)
	if len(rest) < 2 || rest[0] != '"' || rest[len(rest)-1] != '"' {
		return value, nil
	}

	var content strings.Builder
	for rest != "" {
		if rest[0] != '"' {
			return "", fmt.Errorf("the text %s has characters outside of its quotes", value)
		}
		i := 1
		for ; i < len(rest) && rest[i] != '"'; i++ {
			if rest[i] != '\\' {
				content.WriteByte(rest[i])
				continue
			}
			if i+3 < len(rest) {
				if n, err := strconv.ParseUint(rest[i+1:i+4], 10, 8); err == nil {
					content.WriteByte(byte(n))
					i += 3
					continue
				}
			}
			if i+1 < len(rest) {
				i++
				content.WriteByte(rest[i])
			}
		}
		if i >= len(rest) {
			return "", fmt.Errorf("the text %s has a quote that is not closed", value)
		}
		rest = strings.TrimSpace(rest[i+1:])
	}
	return content.String(), nil
}

// txtRecord returns a text as it is if the platform can quote it, otherwise
// as strings in quotes of at most 255 bytes each, the limit of DNS.
func txtRecord(content string) string {
	plain := content != "" && len(content) <= 255 && content == strings.TrimSpace(content) && !strings.ContainsFunc(content, func(r rune) bool {
		return r < ' ' || r > '~' || r == '"' || r == '\\'
	})
	if plain {
		return content
	}

	var parts []string
	for len(content) > 255 {
		parts = append(parts, quote(content[:255]))
		content = content[255:]
	}
	return strings.Join(append(parts, quote(content)), " ")
}

func quote(content string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := range len(content) {
		switch c := content[i]; {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < ' ' || c > '~':
			fmt.Fprintf(&b, "\\%03d", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}
