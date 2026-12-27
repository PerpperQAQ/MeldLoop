package domain

import "regexp"

// CoordinationRoute identifies the service and model authorized to read a task pair.
type CoordinationRoute struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// The original workbench stored only the DeepSeek key. Its destination is known.
func LegacyCoordinationRoute() CoordinationRoute {
	return CoordinationRoute{Provider: "deepseek", Model: "deepseek-v4-flash"}
}

func (r CoordinationRoute) Endpoint() string {
	switch r.Provider {
	case "openai":
		return "https://api.openai.com/v1/chat/completions"
	case "deepseek":
		return "https://api.deepseek.com/chat/completions"
	case "openrouter":
		return "https://openrouter.ai/api/v1/chat/completions"
	default:
		return ""
	}
}

var coordinationModelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,191}$`)

func (r CoordinationRoute) Valid() bool {
	return r.Endpoint() != "" && coordinationModelID.MatchString(r.Model)
}
