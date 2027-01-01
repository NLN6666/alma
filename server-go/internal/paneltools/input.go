package paneltools

import (
	"encoding/json"
	"regexp"
	"slices"
	"unicode/utf8"
)

// Only the closed subset used by catalog.json. Reject unknown fields before
// approval so a card never displays parameters the adapter will discard.
type field struct {
	Type                           string
	Properties                     map[string]field
	Required, Enum                 []string
	Pattern                        string
	MinLength, MaxLength, MaxItems int
	Items                          *field
}

var decimal = regexp.MustCompile("^(0|[1-9][0-9]*)$")
var projectID = regexp.MustCompile("^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$")

func (s field) valid(input any) bool {
	switch s.Type {
	case "object":
		o, ok := input.(map[string]any)
		if !ok {
			return false
		}
		for _, k := range s.Required {
			if _, ok := o[k]; !ok {
				return false
			}
		}
		for k, v := range o {
			if !s.Properties[k].valid(v) {
				return false
			}
		}
		return true
	case "boolean":
		_, ok := input.(bool)
		return ok
	case "string":
		str, ok := input.(string)
		n := utf8.RuneCountInString(str)
		if !ok || n < s.MinLength || s.MaxLength > 0 && n > s.MaxLength || len(s.Enum) > 0 && !slices.Contains(s.Enum, str) {
			return false
		}
		switch s.Pattern {
		case "":
			return true
		case decimal.String():
			return decimal.MatchString(str)
		case projectID.String():
			return projectID.MatchString(str)
		}
	case "array":
		items, ok := input.([]any)
		if !ok || s.Items == nil || len(items) > s.MaxItems {
			return false
		}
		for _, item := range items {
			if !s.Items.valid(item) {
				return false
			}
		}
		return true
	}
	return false
}
func (b *Binding) Valid(name string, args any) bool {
	if b == nil || !slices.Contains(b.Tools, name) {
		return false
	}
	data, err := json.Marshal(args)
	var fields field
	var input any
	if err != nil || len(data) > 65536 || json.Unmarshal(Specs[name].InputSchema, &fields) != nil || json.Unmarshal(data, &input) != nil || !fields.valid(input) {
		return false
	}
	if b.Scope == "node" && projectRead(name) {
		project, _ := input.(map[string]any)["project"].(string)
		return b.IsProduction() && b.Initial != "CollabReview" && !b.reviewUnavailable &&
			(project == b.Project || name == "CollabSearch" && project == "")
	}
	return true
}
