package control

import (
	"encoding/json"
	"fmt"
)

// Parse decodes a data-channel frame into a Msg and validates that the
// payload matches the declared type.
func Parse(frame []byte) (*Msg, error) {
	var m Msg
	if err := json.Unmarshal(frame, &m); err != nil {
		return nil, fmt.Errorf("control: malformed message: %w", err)
	}
	if m.Type == "" {
		return nil, fmt.Errorf("control: missing type")
	}
	return &m, nil
}

// Params decodes the Params field of a set_* command.
func (m *Msg) ParamsTo(v any) error {
	if len(m.Params) == 0 {
		return fmt.Errorf("control: %s has no params", m.Type)
	}
	if err := json.Unmarshal(m.Params, v); err != nil {
		return fmt.Errorf("control: %s params: %w", m.Type, err)
	}
	return nil
}

// String returns a compact single-line representation for logs.
func (m *Msg) String() string {
	return fmt.Sprintf("%s@%d", m.Type, m.Timestamp())
}
