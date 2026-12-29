//go:build !linux && !darwin

package decisionmcp

import (
	"context"
	"encoding/json"
	"errors"
)

func Ask(context.Context, json.RawMessage, string) (json.RawMessage, error) {
	return nil, errors.New("Alma desktop decisions are unavailable on this platform")
}
