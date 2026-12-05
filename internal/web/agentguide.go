package web

import (
	_ "embed"
	"net/http"
	"text/template"

	"github.com/varomnrg/gambar/internal/config"
)

// The agent guide is a Markdown page at /agent-guide.md on both sites, written for an AI agent
// setting gambar up for a human and using it. It carries the site's own addresses.

//go:embed agentguide.md
var agentGuideSrc string

var agentGuide = template.Must(template.New("agent-guide").Parse(agentGuideSrc))

// AgentGuidePath is where the guide is served.
const AgentGuidePath = "/agent-guide.md"

func (s *Server) agentGuideHandler(site func(config.Config) string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		cfg := s.App.Cfg
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
		agentGuide.Execute(w, map[string]string{
			"Base": site(cfg), "PublicBase": cfg.PublicBaseURL, "PrivateBase": cfg.PrivateBaseURL,
			"PublicMCP": cfg.PublicBaseURL + "/mcp", "PrivateMCP": cfg.PrivateBaseURL + "/mcp",
		})
	}
}

// SetupPrompt is what the human pastes into an agent to have it connect gambar. With a token the
// agent can finish alone; without one it asks.
func (s *Server) SetupPrompt(token string) string {
	p := "Read " + s.App.Cfg.PublicBaseURL + AgentGuidePath + " and set up the gambar MCP server for me."
	if token != "" {
		p += " Use this token: " + token
	}
	return p
}
