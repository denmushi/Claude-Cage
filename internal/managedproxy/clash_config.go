package managedproxy

import (
	"bytes"
	"encoding/json"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// UnmarshalClashConfig keeps the same YAML decoder for JSON configurations,
// including its duplicate-key checks, integer precision and provider order.
// YAML reads each Unicode escape independently, so combine only JSON's valid
// UTF-16 pairs first. Leave unpaired surrogates for the decoder to reject.
func UnmarshalClashConfig(data []byte, dest any) error {
	if bytes.Contains(data, []byte(`\u`)) && json.Valid(data) {
		var normalized []byte
		start := 0
		for i := 0; i+12 <= len(data); i++ {
			if data[i] != '\\' {
				continue
			}
			if data[i+1] != 'u' || data[i+6] != '\\' || data[i+7] != 'u' {
				i++ // In particular, a literal backslash consumes the second slash.
				continue
			}
			// json.Valid guarantees four hex digits per escape.
			hi, _ := strconv.ParseUint(string(data[i+2:i+6]), 16, 16)
			lo, _ := strconv.ParseUint(string(data[i+8:i+12]), 16, 16)
			pair := utf16.DecodeRune(rune(hi), rune(lo))
			if pair == utf8.RuneError {
				continue
			}
			normalized = append(normalized, data[start:i]...)
			normalized = utf8.AppendRune(normalized, pair)
			start = i + 12
			i = start - 1
		}
		if start != 0 {
			data = append(normalized, data[start:]...)
		}
	}
	return yaml.Unmarshal(data, dest)
}
