package shared

import (
	"os"

	"gopkg.in/yaml.v3"
)

type StringWithEnv string

func (e *StringWithEnv) UnmarshalYAML(value *yaml.Node) error {
	var str string
	if err := value.Decode(&str); err != nil {
		return err
	}
	*e = StringWithEnv(os.ExpandEnv(str))
	return nil
}
