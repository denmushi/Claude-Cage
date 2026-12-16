package workbench

import (
	"net/http"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

func (s *Server) appAbout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonReply(w, version.CurrentBuild())
		return
	}
	path := s.appUpdateConfigPath
	if path == "" {
		path = s.configPath
	}
	jsonReply(w, appupdate.CheckAbout(r.Context(), path))
}
