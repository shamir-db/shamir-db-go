package ids

import "strings"

const alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// maxText is the longest text of 16 bytes.
const maxText = 22

// FormatRecord gives the base58btc text of a record id.
func FormatRecord(id [16]byte) string {
	var text [maxText]byte
	at := len(text)
	zeros := 0
	for zeros < len(id) && id[zeros] == 0 {
		zeros++
	}
	for start := zeros; start < len(id); {
		rest := 0
		for i := start; i < len(id); i++ {
			rest = rest<<8 | int(id[i])
			id[i] = byte(rest / 58)
			rest %= 58
		}
		at--
		text[at] = alphabet[rest]
		for start < len(id) && id[start] == 0 {
			start++
		}
	}
	for range zeros {
		at--
		text[at] = alphabet[0]
	}
	return string(text[at:])
}

// ParseRecord reads the text of a record id. Only the text of FormatRecord is accepted.
func ParseRecord(text string) (id [16]byte, ok bool) {
	if len(text) > maxText {
		return id, false
	}
	for i := range len(text) {
		carry := strings.IndexByte(alphabet, text[i])
		if carry < 0 {
			return [16]byte{}, false
		}
		for at := len(id) - 1; at >= 0; at-- {
			carry += int(id[at]) * 58
			id[at] = byte(carry)
			carry >>= 8
		}
		if carry != 0 {
			return [16]byte{}, false
		}
	}
	if FormatRecord(id) != text {
		return [16]byte{}, false
	}
	return id, true
}
