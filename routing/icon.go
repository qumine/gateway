package routing

import (
	"bytes"
	"encoding/base64"
	"image/png"
	"strings"
)

func validJavaIcon(icon string) bool {
	data, ok := strings.CutPrefix(icon, "data:image/png;base64,")
	if !ok || len(data) > 24576 {
		return false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil {
		return false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width != 64 || cfg.Height != 64 {
		return false
	}
	_, err = png.Decode(bytes.NewReader(raw))
	return err == nil
}
