package core

import "encoding/json"

func hookTestNoReason(b []byte, v any) {
	json.Unmarshal(b, v) //nolint:errcheck
}
