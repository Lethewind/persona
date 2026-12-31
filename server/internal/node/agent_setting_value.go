package node

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// checkSettingValue validates one row of the shared agent settings wire record.
// Grok and the other TOML-backed agent pages use the same option shapes.
// checkSettingValue: a value of the option's type (nil = back to the default).
func checkSettingValue(def ClaudeSetting, value any) error {
	if value == nil {
		return nil
	}
	switch def.Type {
	case "bool":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s must be true or false", def.Key)
		}
	case "enum":
		s, _ := value.(string)
		for _, o := range def.Options {
			if o == s {
				return nil
			}
		}
		return fmt.Errorf("%s must be one of %v", def.Key, def.Options)
	case "string":
		if _, ok := value.(string); !ok {
			return fmt.Errorf("%s must be a string", def.Key)
		}
	}
	return nil
}

var (
	tomlTable = lazyre.New(`^\s*\[`)
	tomlKV    = lazyre.New(`^\s*([A-Za-z0-9_-]+)\s*=\s*(.*)$`)
)
