package httpapi

import (
	"net/http"

	"github.com/farravid/farranest/internal/configfile"
)

func (s *Server) configFileRoutes() []Route {
	return []Route{
		r("GET", "/config-file", "Settings", "configFileGet", "The configuration file (FARRANEST_CONFIG_PATH): whether it is in use and what is wrong with it", "read").with(s.configFileGet).io("", "ConfigFileStatus"),
		r("GET", "/config-file/export", "Settings", "configFileExport", "The monitors as a configuration file, with a variable name in place of each secret", "admin").with(s.configFileExport).stream("application/yaml"),
	}
}

func (s *Server) configFileGet(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.ConfigFile.Status())
}

func (s *Server) configFileExport(w http.ResponseWriter, r *http.Request, c *req) {
	b, err := configfile.Export(s.Engine.Views(), s.ConfigFile.Machines())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="farranest.yaml"`)
	w.Write(b)
}
