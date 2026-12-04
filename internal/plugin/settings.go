package plugin

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Setting is a host-rendered field. Credentials are masked in the UI and never
// part of the installed package. Values are sent only to the owning plugin.
type Setting struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
	Default     any    `json:"default"`
	Secret      bool   `json:"secret,omitempty"`
	Minimum     int    `json:"minimum,omitempty"`
	Maximum     int    `json:"maximum,omitempty"`
}

func (s Setting) Validate(value any) (any, error) {
	invalid := func() (any, error) { return nil, fmt.Errorf("invalid value for %s", s.Title) }
	switch s.Type {
	case "string":
		v, ok := value.(string)
		if !ok || len(v) > 4096 || !utf8.ValidString(v) || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return invalid()
		}
		return v, nil
	case "integer":
		var n float64
		switch v := value.(type) {
		case int:
			n = float64(v)
		case float64:
			n = v
		case json.Number:
			var err error
			n, err = strconv.ParseFloat(string(v), 64)
			if err != nil {
				return invalid()
			}
		default:
			return invalid()
		}
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || n < float64(s.Minimum) || n > float64(s.Maximum) {
			return nil, fmt.Errorf("invalid value for %s (expected integer %d–%d)", s.Title, s.Minimum, s.Maximum)
		}
		return int(n), nil
	case "boolean":
		v, ok := value.(bool)
		if !ok {
			return invalid()
		}
		return v, nil
	}
	return invalid()
}

func (s Setting) Parse(input string) (any, error) {
	switch s.Type {
	case "integer":
		n, err := strconv.Atoi(strings.TrimSpace(input))
		if err != nil {
			return nil, fmt.Errorf("%s must be an integer (%d–%d)", s.Title, s.Minimum, s.Maximum)
		}
		return s.Validate(n)
	case "boolean":
		switch strings.ToLower(strings.TrimSpace(input)) {
		case "true", "1", "yes", "on":
			return true, nil
		case "false", "0", "no", "off":
			return false, nil
		default:
			return nil, fmt.Errorf("%s must be true or false", s.Title)
		}
	}
	return s.Validate(strings.TrimSpace(input))
}

func (m Manifest) validateSettings() error {
	if m.SettingsTestCommand != "" {
		found := false
		for _, command := range m.Commands {
			if command.ID == m.SettingsTestCommand {
				found = true
			}
		}
		if !found || len(m.Settings) == 0 {
			return fmt.Errorf("settingsTestCommand must reference a declared command and settings")
		}
	}
	for _, command := range m.Commands {
		if command.SettingsTest && len(m.Settings) == 0 {
			return fmt.Errorf("configuration test commands require settings")
		}
	}
	if len(m.Settings) > 32 {
		return fmt.Errorf("declare at most 32 settings")
	}
	seen := map[string]bool{}
	for _, s := range m.Settings {
		if !identifier.MatchString(s.ID) || seen[s.ID] || !label(s.Title, 100) || utf8.RuneCountInString(s.Description) > 500 {
			return fmt.Errorf("invalid or duplicate plugin setting")
		}
		seen[s.ID] = true
		if s.Type != "string" && s.Type != "integer" && s.Type != "boolean" {
			return fmt.Errorf("unsupported setting type")
		}
		if s.Type == "integer" && (s.Secret || s.Minimum > s.Maximum || s.Minimum < -1000000000 || s.Maximum > 1000000000) {
			return fmt.Errorf("invalid integer setting bounds")
		}
		if (s.Type == "string" || s.Type == "boolean") && (s.Minimum != 0 || s.Maximum != 0) {
			return fmt.Errorf("%s setting cannot have numeric bounds", s.Type)
		}
		if s.Type == "boolean" && s.Secret {
			return fmt.Errorf("boolean setting cannot be secret")
		}
		if s.Secret && s.Default != "" {
			return fmt.Errorf("secret defaults must be empty")
		}
		if _, err := s.Validate(s.Default); err != nil {
			return err
		}
	}
	return nil
}

func (m Manifest) ResolveSettings(values map[string]any) (map[string]any, error) {
	if len(m.Settings) == 0 {
		return nil, nil
	}
	resolved := make(map[string]any, len(m.Settings))
	for _, s := range m.Settings {
		value, ok := values[s.ID]
		if !ok {
			value = s.Default
		}
		checked, err := s.Validate(value)
		if err != nil {
			return nil, err
		}
		resolved[s.ID] = checked
	}
	return resolved, nil
}

// IsSettingsTest includes the original single diagnostic command and additional
// diagnostic actions. Every such action must remain document-free and read-only.
func (m Manifest) IsSettingsTest(id string) bool {
	if id != "" && id == m.SettingsTestCommand {
		return true
	}
	for _, c := range m.Commands {
		if c.ID == id && c.SettingsTest {
			return true
		}
	}
	return false
}
