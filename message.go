package main

import (
	"bytes"
)

const (
	crlf     = "\r\n"
	lineFeed = "\n"
	endHdr   = "\r\n\r\n"
)

// toLF converts CRLF line endings to LF.
func toLF(msg []byte) []byte { return bytes.ReplaceAll(msg, []byte(crlf), []byte(lineFeed)) }

// prepareMessage normalizes line endings to CRLF, as RFC 5322 requires, and removes the Bcc
// header: Bcc recipients travel in the envelope only, like an MTA does.
func prepareMessage(msg []byte) []byte {
	msg = bytes.ReplaceAll(toLF(msg), []byte(lineFeed), []byte(crlf))

	return removeHeader(msg, "Bcc")
}

// removeHeader drops every occurrence of the named header, folded lines included, from a CRLF message.
func removeHeader(msg []byte, name string) []byte {
	header, body, found := bytes.Cut(msg, []byte(endHdr))

	var out bytes.Buffer

	out.Grow(len(msg))

	skipping := false

	for line := range bytes.SplitSeq(header, []byte(crlf)) {
		folded := len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
		if !folded {
			key, _, ok := bytes.Cut(line, []byte(":"))
			skipping = ok && bytes.EqualFold(bytes.TrimSpace(key), []byte(name))
		}

		if !skipping {
			out.Write(line)
			out.WriteString(crlf)
		}
	}

	if !found {
		// headers only, no body: keep the input's lack of a separator
		return bytes.TrimSuffix(out.Bytes(), []byte(crlf))
	}

	out.WriteString(crlf)
	out.Write(body)

	return out.Bytes()
}
