package engine

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Lazy string representation (String.kind == strLazy).
//
// A lazy string holds its immutable source bytes in String.s and its
// pre-counted UTF-16 code-unit length in String.n, deferring UTF-16 (or
// JSON-escape) decoding until an operation needs the code units. On first
// content read, decodeLazy builds a flat strASCII or strUTF16 *String and
// publishes it atomically via String.flat CAS, so concurrent readers across
// runtimes are race-free and decode at most once.
//
// Operations that do not need UTF-16 code units avoid decoding altogether:
//   - Len() returns s.n directly.
//   - IsASCII() reads lazyASCII directly.
//   - GoString() and ToGo return s.s directly when lazyValidUTF8 is set.
//   - wtf8() returns s.s directly when lazyValidUTF8 or lazySrcWTF8 is set.
//   - AppendJSON copies s.s directly when lazyJSONPlain is set, or quotes s.s
//     in UTF-8 when lazyValidUTF8 is set.
//   - JSON.stringify writes UTF-16 directly from s.s when lazyJSONPlain is set,
//     without caching a decoded slice on s.
//   - Equals compares two lazy strings without decoding when they share the
//     same source encoding and backing string, or when both carry lazyValidUTF8.

// Lazy string flags stored in String.lazyFlags (immutable after construction).
const (
	lazySrcMask uint8 = 0x03 // 2-bit source encoding
	lazySrcUTF8 uint8 = 0    // Go UTF-8 bytes (invalid bytes -> U+FFFD; always non-ASCII)
	lazySrcWTF8 uint8 = 1    // WTF-8 JSON literal without escapes containing lone surrogate(s) (non-ASCII)
	lazySrcJSON uint8 = 2    // Validated JSON string literal body with escapes (may be ASCII or UTF-16)

	lazyValidUTF8 uint8 = 1 << 2 // s.s is valid UTF-8 with no escapes or lone surrogates
	lazyJSONPlain uint8 = 1 << 3 // s.s is valid UTF-8, no escapes/surrogates, no < 0x20, '"', or '\\'
	lazyASCII     uint8 = 1 << 4 // decoded content is all-ASCII (only possible for lazySrcJSON)
)

// FromHostString converts a Go (UTF-8) string passed from the host.
// ASCII strings are wrapped zero-copy as strASCII (recording jsonPlain in the
// same scan when len(g) >= jsonPlainMin). Non-ASCII strings are kept as
// strLazy with their immutable source UTF-8 bytes and pre-counted UTF-16 code
// unit length, decoding to UTF-16 at most once via atomic CAS on first
// character/content read.
func FromHostString(g string) *String {
	if len(g) == 0 {
		return emptyString
	}
	var s String
	initHostString(&s, g)
	return &s
}

// initHostString initializes *dst from the non-empty Go string g without
// allocating a decoded UTF-16 buffer for non-ASCII input. It panics if the
// UTF-16 length exceeds MaxStringLength (avoiding int32 wrap on >= 2 GiB
// strings).
func initHostString(dst *String, g string) {
	if !tryInitHostString(dst, g, MaxStringLength) {
		panic("moejs: string length exceeds MaxStringLength")
	}
}

// tryInitHostString initializes *dst from the non-empty Go string g without
// allocating a decoded UTF-16 buffer for non-ASCII input, reporting false if
// the UTF-16 code-unit length exceeds limit (preventing int32 wrap).
func tryInitHostString(dst *String, g string, limit int) bool {
	if int64(len(g)) > int64(limit)*3 {
		return false
	}
	if len(g) >= jsonPlainMin {
		i := jsonScan(g, 0, swarMSB)
		if i == len(g) {
			if len(g) > limit {
				return false
			}
			*dst = String{s: g, n: int32(len(g)), kind: strASCII, jsonPlain: true}
			return true
		}
		if g[i] < 0x80 {
			if isASCII(g[i+1:]) {
				if len(g) > limit {
					return false
				}
				*dst = String{s: g, n: int32(len(g)), kind: strASCII}
				return true
			}
			n, valid, _ := scanHostUTF8(g, i+1, false)
			if n > limit {
				return false
			}
			flags := lazySrcUTF8
			if valid {
				flags |= lazyValidUTF8
			}
			*dst = String{s: g, n: int32(n), kind: strLazy, lazyFlags: flags}
			return true
		}
		n, valid, plain := scanHostUTF8(g, i, true)
		if n > limit {
			return false
		}
		flags := lazySrcUTF8
		if valid {
			flags |= lazyValidUTF8
			if plain {
				flags |= lazyJSONPlain
			}
		}
		*dst = String{s: g, n: int32(n), kind: strLazy, lazyFlags: flags}
		return true
	}
	if isASCII(g) {
		if len(g) > limit {
			return false
		}
		*dst = String{s: g, n: int32(len(g)), kind: strASCII}
		return true
	}
	i := jsonScan(g, 0, swarMSB)
	plainPrefix := i < len(g) && g[i] >= 0x80
	start := i
	if !plainPrefix {
		start = i + 1
	}
	n, valid, plain := scanHostUTF8(g, start, plainPrefix)
	if n > limit {
		return false
	}
	flags := lazySrcUTF8
	if valid {
		flags |= lazyValidUTF8
		if plain {
			flags |= lazyJSONPlain
		}
	}
	*dst = String{s: g, n: int32(n), kind: strLazy, lazyFlags: flags}
	return true
}

// NewString converts a Go (UTF-8) string into a JavaScript string in realm r,
// enforcing the string length limit and charging MaxAllocBytes upfront for
// both ASCII and lazy UTF-16 strings. Prefer NewString over FromHostString
// whenever a *Realm is available so host strings respect the realm budget.
func (r *Realm) NewString(g string) (*String, error) {
	return r.fromHostString(g)
}

// fromHostString converts a Go string from the host in realm r, enforcing
// maxStringLength and charging MaxAllocBytes upfront for both ASCII strings
// and the decoded storage size of lazy strings so host strings never bypass
// the allocation budget.
func (r *Realm) fromHostString(g string) (*String, error) {
	if len(g) == 0 {
		return emptyString, nil
	}
	if int64(len(g)) > int64(maxStringLength)*3 {
		return nil, r.invalidStringLength()
	}
	var s String
	if !tryInitHostString(&s, g, maxStringLength) {
		return nil, r.invalidStringLength()
	}
	if r.allocMax > 0 {
		cost := allocStringHdr + int64(len(g))
		if s.kind == strLazy {
			cost = s.lazyDecodedCost()
		}
		if err := r.charge(cost); err != nil {
			return nil, err
		}
	}
	return &s, nil
}

// lazyDecodedCost returns the estimated byte cost of materializing s.
func (s *String) lazyDecodedCost() int64 {
	if s.lazyFlags&lazyASCII != 0 {
		return int64(s.n) + allocStringHdr
	}
	return int64(s.n)*2 + allocStringHdr
}

// scanHostUTF8 scans g from start (g[:start] is known ASCII with start code
// units and JSON-plain status plainPrefix) and returns the total UTF-16 code
// unit count, whether g is valid UTF-8, and whether g is valid UTF-8 with no
// byte that JSON quoting escapes.
func scanHostUTF8(g string, start int, plainPrefix bool) (n int, valid, plain bool) {
	n = start
	valid = true
	plain = plainPrefix
	for i := start; i < len(g); {
		if g[i] < 0x80 {
			next := jsonScan(g, i, swarMSB)
			n += next - i
			i = next
			if i >= len(g) {
				break
			}
			if g[i] < 0x80 {
				plain = false
				n++
				i++
				continue
			}
		}
		rn, w := utf8.DecodeRuneInString(g[i:])
		if rn == utf8.RuneError && w == 1 {
			valid = false
			plain = false
			n++
			i++
			continue
		}
		i += w
		if rn >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n, valid, plain
}

// countWTF8Units counts the UTF-16 code units of the WTF-8 string s and
// reports whether it contains any WTF-8 encoded lone surrogate
// (0xED 0xA0..0xBF 0x80..0xBF).
func countWTF8Units(s string) (n int, hasLoneSurrogate bool) {
	for i := 0; i < len(s); {
		c := s[i]
		if c < 0x80 {
			next := jsonScan(s, i, swarMSB)
			n += next - i
			i = next
			if i >= len(s) {
				break
			}
			if s[i] < 0x80 {
				n++
				i++
				continue
			}
			c = s[i]
		}
		if c == 0xED && i+2 < len(s) && s[i+1] >= 0xA0 && s[i+1] <= 0xBF && s[i+2] >= 0x80 && s[i+2] <= 0xBF {
			hasLoneSurrogate = true
			n++
			i += 3
			continue
		}
		rn, w := utf8.DecodeRuneInString(s[i:])
		i += w
		if rn >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n, hasLoneSurrogate
}

// decodeLazy decodes a strLazy into a fresh flat *String (strASCII or
// strUTF16). Called at most once per winning CAS in flattenSlow.
func (s *String) decodeLazy() *String {
	switch s.lazyFlags & lazySrcMask {
	case lazySrcUTF8:
		u := appendUTF16(make([]uint16, 0, s.n), s.s)
		return &String{u: u, n: s.n, kind: strUTF16}
	case lazySrcWTF8:
		u := appendWTF8Units(make([]uint16, 0, s.n), s.s)
		return &String{u: u, n: s.n, kind: strUTF16}
	case lazySrcJSON:
		return decodeLazyJSON(s.s, int(s.n), s.lazyFlags&lazyASCII != 0)
	}
	panic("moejs: unknown lazy string encoding")
}

// decodeLazyJSON decodes a syntax-validated JSON string literal body (without
// surrounding quotes) of known code-unit length n and ASCII flag.
func decodeLazyJSON(src string, n int, ascii bool) *String {
	if ascii {
		out, b := newASCIIBuf(n)
		pos := 0
		for i := 0; i < len(src); {
			j := strings.IndexByte(src[i:], '\\')
			if j < 0 {
				pos += copy(b[pos:], src[i:])
				break
			}
			if j > 0 {
				pos += copy(b[pos:], src[i:i+j])
			}
			i += j + 1
			switch src[i] {
			case '"', '\\', '/':
				b[pos] = src[i]
				i++
			case 'b':
				b[pos] = '\b'
				i++
			case 'f':
				b[pos] = '\f'
				i++
			case 'n':
				b[pos] = '\n'
				i++
			case 'r':
				b[pos] = '\r'
				i++
			case 't':
				b[pos] = '\t'
				i++
			case 'u':
				b[pos] = byte(parseHex4(src, i+1))
				i += 5
			}
			pos++
		}
		return out
	}
	u := make([]uint16, 0, n)
	u = appendLazyJSONUnits(u, src)
	return &String{u: u, n: int32(n), kind: strUTF16}
}

// appendLazyJSONUnits appends the decoded UTF-16 code units of a validated
// JSON string literal body to u.
func appendLazyJSONUnits(u []uint16, src string) []uint16 {
	for i := 0; i < len(src); {
		j := strings.IndexByte(src[i:], '\\')
		if j < 0 {
			return appendWTF8Units(u, src[i:])
		}
		if j > 0 {
			u = appendWTF8Units(u, src[i:i+j])
		}
		i += j + 1
		switch src[i] {
		case '"', '\\', '/':
			u = append(u, uint16(src[i]))
			i++
		case 'b':
			u = append(u, '\b')
			i++
		case 'f':
			u = append(u, '\f')
			i++
		case 'n':
			u = append(u, '\n')
			i++
		case 'r':
			u = append(u, '\r')
			i++
		case 't':
			u = append(u, '\t')
			i++
		case 'u':
			u = append(u, parseHex4(src, i+1))
			i += 5
		}
	}
	return u
}

// parseHex4 parses 4 already-validated hex digits at src[i:i+4].
func parseHex4(src string, i int) uint16 {
	return uint16(digitValue(src[i]))<<12 |
		uint16(digitValue(src[i+1]))<<8 |
		uint16(digitValue(src[i+2]))<<4 |
		uint16(digitValue(src[i+3]))
}

// appendLazyUnits appends the UTF-16 code units of a strLazy s directly to u
// without materializing an intermediate slice on s.
func appendLazyUnits(u []uint16, s *String) []uint16 {
	if f := s.flat.Load(); f != nil {
		return appendUnits(u, f)
	}
	switch s.lazyFlags & lazySrcMask {
	case lazySrcUTF8:
		return appendUTF16(u, s.s)
	case lazySrcWTF8:
		return appendWTF8Units(u, s.s)
	case lazySrcJSON:
		return appendLazyJSONUnits(u, s.s)
	}
	panic("moejs: unknown lazy string encoding")
}

// quoteLazyPlainUTF16 writes the valid, JSON-plain UTF-8 string src (with n
// UTF-16 code units) into js.sb as UTF-16 without decoding or caching s.flat.
func (js *jsonStringifier) quoteLazyPlainUTF16(src string, n int) error {
	if err := js.checkQuoteBound(n+1, true); err != nil {
		return err
	}
	sb := &js.sb
	sb.upgrade()
	sb.Grow(n + 1)
	u := sb.u
	var k int64
	for _, r := range src {
		if err := interruptEvery(js.r, k); err != nil {
			sb.u = u
			return err
		}
		k++
		if r < 0x10000 {
			u = append(u, uint16(r))
			continue
		}
		hi, lo := utf16.EncodeRune(r)
		u = append(u, uint16(hi), uint16(lo))
	}
	sb.u = u
	return nil
}
