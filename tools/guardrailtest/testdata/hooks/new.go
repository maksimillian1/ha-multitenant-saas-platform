package core

import "encoding/json"

func hookTestNewFinding(b []byte, v any) {
	json.Unmarshal(b, v)
}
