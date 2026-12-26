package httpserver

import (
	"encoding/json"

	"webfile/internal/archive"
)

func (s *Server) trackCompressionStage(stage archive.CompressionStage) (func() error, error) {
	receipt, err := json.Marshal(stage)
	if err != nil {
		return nil, err
	}
	return s.ops.TrackCompressionStage(stage.Directory, receipt)
}
