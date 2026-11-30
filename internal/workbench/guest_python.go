package workbench

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
)

// inlinePython is a python3 -c program that runs script, carried compressed.
// A guest command is an ssh argument quoted twice, and Windows limits the
// whole command line to 32767 characters: device_reset.py alone outgrew it
// on 2026-11-30 (CreateProcess failed with error 206, so every reset and
// restore failed on Windows). name labels tracebacks. The script still runs
// as __main__ with the same sys.argv as under a plain -c.
func inlinePython(name, script string) string {
	var packed bytes.Buffer
	w, _ := zlib.NewWriterLevel(&packed, zlib.BestCompression)
	_, _ = w.Write([]byte(script))
	_ = w.Close()
	return "import base64,zlib;exec(compile(zlib.decompress(base64.b64decode('" +
		base64.StdEncoding.EncodeToString(packed.Bytes()) + "')),'" + name + "','exec'))"
}
