package core

import "encoding/json"

func hookTestOldFinding(b []byte, v any) {
	json.Unmarshal(b, v)
}
