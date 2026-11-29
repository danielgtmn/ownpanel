package oauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"mime"
	"net/http"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/mail/config"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// resourceMetadata is the protected-resource metadata of /mcp (RFC 9728).
func (s *Server) resourceMetadata(w http.ResponseWriter, r *http.Request) {
	dir := s.o.Backend.Directory()
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 Resource(dir),
		"authorization_servers":    []string{Issuer(dir)},
		"scopes_supported":         []string{Scope},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "Mailbox on " + dir.Hostname(),
	})
}

// serverMetadata is the authorization-server metadata (RFC 8414).
func (s *Server) serverMetadata(w http.ResponseWriter, r *http.Request) {
	dir := s.o.Backend.Directory()
	iss := Issuer(dir)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         iss,
		"authorization_endpoint":                         iss + AuthorizePath,
		"token_endpoint":                                 iss + TokenPath,
		"registration_endpoint":                          iss + RegisterPath,
		"revocation_endpoint":                            iss + RevokePath,
		"scopes_supported":                               []string{Scope},
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	})
}

// notice puts a message into the mailbox's inbox saying a program was
// connected, so a connection the person did not make shows up where they
// look. Failures are logged only: the connection stands.
func (s *Server) notice(ctx context.Context, m *config.Mailbox, g storage.MCPGrant) {
	dir := s.o.Backend.Directory()
	host := dir.Hostname()
	name := g.Name
	if g.SelfReported {
		name += " (name given by the program)"
	}
	rights := Rights(g.Rights).Normalize()
	var can []string
	can = append(can, "search and read your mail")
	if rights.Has(RightOrganise) {
		can = append(can, "mark, move and delete messages, manage folders and drafts, and set your out-of-office reply")
	}
	switch {
	case rights.Has(RightSendOutside):
		can = append(can, "send mail in your name to anyone")
	case rights.Has(RightSendInside):
		can = append(can, "send mail in your name within your organisation")
	}
	now := s.o.Now()
	id := make([]byte, 16)
	rand.Read(id)
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s <postmaster@%s>\r\n", mime.QEncoding.Encode("utf-8", "Mail server "+host), host)
	fmt.Fprintf(&b, "To: <%s>\r\n", m.Address)
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", g.Name+" can now use your mailbox"))
	fmt.Fprintf(&b, "Date: %s\r\n", now.Format("Mon, 02 Jan 2006 15:04:05 -0700"))
	fmt.Fprintf(&b, "Message-ID: <%s@%s>\r\n", hex.EncodeToString(id), host)
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
	text := "A program was connected to your mailbox " + m.Address + ":\n\n" +
		"  " + name + "\n  from " + g.Host + "\n\n" +
		"It may now:\n\n  - " + strings.Join(can, "\n  - ") + "\n\n" +
		"You can remove it at any time on your mailbox's page, https://" + host + "/ (section \"AI programs\").\n\n" +
		"If you did not connect it, remove it there and change your password: changing the password\n" +
		"disconnects every program at once.\n"
	b.WriteString(strings.ReplaceAll(text, "\n", "\r\n"))
	st := s.o.Backend.Store()
	if err := st.EnsureMailbox(ctx, m.StorageID); err != nil {
		s.log.Error("mail: notice of a connected program", "err", err)
		return
	}
	if _, err := st.Append(ctx, m.StorageID, storage.Inbox, &b, storage.AppendOptions{}); err != nil {
		s.log.Error("mail: notice of a connected program", "err", err)
	}
}
