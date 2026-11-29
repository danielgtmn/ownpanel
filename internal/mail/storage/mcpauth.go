package storage

import (
	"context"
	"errors"
	"time"

	"github.com/danielgtmn/ablage"
)

// Programs connected to a mailbox (package oauth, G7b): the programs
// (mcp_clients), what a mailbox allowed each connection (mcp_grants) and
// the codes and tokens of a connection (mcp_tokens). Codes and tokens are
// stored as their SHA-256 only (the row id); the values themselves never
// are.

// Kinds of clients and tokens.
const (
	MCPClientMetadata   = "metadata"   // client id is the address of its metadata document
	MCPClientRegistered = "registered" // registered itself (dynamic registration)

	mcpCode    = "code"
	mcpAccess  = "access"
	mcpRefresh = "refresh"
)

// Errors of the connection store.
var (
	// ErrMCPClientsFull: the table of programs is full and none of them
	// was never authorised.
	ErrMCPClientsFull = errors.New("too many programs registered")
	// ErrMCPGrantsFull: the mailbox has as many connections as it may.
	ErrMCPGrantsFull = errors.New("too many programs connected")
	// ErrMCPInvalid: the code or token is unknown, expired or used.
	ErrMCPInvalid = errors.New("invalid or expired")
	// ErrMCPReused: a code or refresh token was used again after it was
	// used up; the connection was ended.
	ErrMCPReused = errors.New("used again; connection ended")
)

// MCPClient is a program that may ask for access.
type MCPClient struct {
	ID           string
	Kind         string
	Name         string // as the program gave it ("" for none), cleaned by package oauth
	RedirectURIs []string
	Created      time.Time
	// Fetched is when a metadata document was fetched last.
	Fetched time.Time
	// Authorised is when a mailbox last connected it (zero: never).
	Authorised time.Time
	// Used is when it last used a token (zero: never).
	Used time.Time
}

// MCPGrant is one connection of a program to a mailbox.
type MCPGrant struct {
	ID        string
	ClientID  string
	StorageID string
	// Credential is a fingerprint of the mailbox's password hash at
	// consent: a changed password ends the grant.
	Credential string
	Rights     int
	// Name, SelfReported and Host describe the program as the consent page
	// showed it.
	Name         string
	SelfReported bool
	Host         string
	// RedirectURI, Challenge (PKCE S256) and Resource belong to the code;
	// RedirectGiven: the authorization request named the redirect address
	// (the token request must then name it too).
	RedirectURI   string
	RedirectGiven bool
	Challenge     string
	Resource      string
	// Active: the code was exchanged; until then the grant is pending.
	Active  bool
	Created time.Time
	// Used is the last use of a token after the code exchange (zero:
	// none yet).
	Used time.Time
}

// MCPTokens are new access and refresh tokens, as hashes.
type MCPTokens struct {
	Access, Refresh               string
	AccessExpires, RefreshExpires time.Time
}

type mcpClientRec struct {
	ID           string    `db:"id,id"`
	Kind         string    `db:"kind"`
	Name         string    `db:"name"`
	RedirectURIs []string  `db:"redirect_uris"`
	Created      time.Time `db:"created"`
	Fetched      time.Time `db:"fetched"`
	Authorised   time.Time `db:"authorised"`
	Used         time.Time `db:"used"`
}

type mcpGrantRec struct {
	ID           string    `db:"id,id"`
	ClientID     string    `db:"client_id,ref=mcp_clients,cascade,index"`
	StorageID    string    `db:"storage_id,index"`
	Credential   string    `db:"credential"`
	Rights       int       `db:"rights"`
	Name         string    `db:"name"`
	SelfReported bool      `db:"self_reported"`
	Host         string    `db:"host"`
	RedirectURI  string    `db:"redirect_uri"`
	RedirectSet  bool      `db:"redirect_given"`
	Challenge    string    `db:"challenge"`
	Resource     string    `db:"resource"`
	Active       bool      `db:"active"`
	Created      time.Time `db:"created"`
	Used         time.Time `db:"used"`
}

// mcpTokenRec: the id is the hex SHA-256 of the code or token.
type mcpTokenRec struct {
	ID      string    `db:"id,id"`
	Kind    string    `db:"kind"`
	GrantID string    `db:"grant_id,ref=mcp_grants,cascade,index"`
	Expires time.Time `db:"expires,index"`
	// UsedAt: a code or refresh token was used up then (zero: not yet).
	UsedAt time.Time `db:"used_at"`
	// Parent is the refresh token (its hash) whose use issued this token
	// ("" for tokens from a code).
	Parent string `db:"parent,index"`
	// GraceUsed: a refresh token was used a second time within the grace;
	// a third use ends the grant.
	GraceUsed bool `db:"grace_used"`
	// Revoked: the token belongs to a chain that lost against a
	// concurrent refresh; it stays until it expires so that using it
	// ends the grant.
	Revoked bool `db:"revoked"`
}

func (r mcpClientRec) client() MCPClient {
	return MCPClient{ID: r.ID, Kind: r.Kind, Name: r.Name, RedirectURIs: r.RedirectURIs, Created: utcOrZero(r.Created),
		Fetched: utcOrZero(r.Fetched), Authorised: utcOrZero(r.Authorised), Used: utcOrZero(r.Used)}
}

func (r mcpGrantRec) grant() MCPGrant {
	return MCPGrant{ID: r.ID, ClientID: r.ClientID, StorageID: r.StorageID, Credential: r.Credential, Rights: r.Rights,
		Name: r.Name, SelfReported: r.SelfReported, Host: r.Host, RedirectURI: r.RedirectURI, RedirectGiven: r.RedirectSet, Challenge: r.Challenge,
		Resource: r.Resource, Active: r.Active, Created: utcOrZero(r.Created), Used: utcOrZero(r.Used)}
}

// MCPClient returns the program with the id.
func (s *Store) MCPClient(ctx context.Context, id string) (MCPClient, bool, error) {
	r, err := s.r.mcpClients.Get(ctx, id)
	if errors.Is(err, ablage.ErrNotFound) {
		return MCPClient{}, false, nil
	}
	if err != nil {
		return MCPClient{}, false, err
	}
	return r.client(), true, nil
}

// PutMCPClient stores a new program, or replaces the one with the same id
// (a metadata document fetched again) keeping when it was created,
// authorised and used. When a new one would make more than max, the oldest
// program never authorised is removed first, except those protect names
// (programs with an authorization request in progress); without one it
// fails with ErrMCPClientsFull.
func (s *Store) PutMCPClient(ctx context.Context, c MCPClient, max int, protect ...string) error {
	return s.write(ctx, func(tx *repos, _ *changes) error {
		old, err := tx.mcpClients.Get(ctx, c.ID)
		switch {
		case err == nil:
			old.Kind, old.Name, old.RedirectURIs, old.Fetched = c.Kind, c.Name, c.RedirectURIs, secOrZero(c.Fetched)
			return tx.mcpClients.Replace(ctx, &old)
		case !errors.Is(err, ablage.ErrNotFound):
			return err
		}
		n, err := tx.mcpClients.Count(ctx, ablage.Cond{})
		if err != nil {
			return err
		}
		if int(n) >= max {
			where := ablage.Eq("authorised", time.Time{})
			if len(protect) > 0 {
				where = ablage.And(where, ablage.Not(ablage.In("id", protect...)))
			}
			victims, err := tx.mcpClients.Find(ctx, ablage.Query{
				Where:   where,
				OrderBy: []ablage.Order{ablage.Asc("created")},
				Limit:   int(n) - max + 1,
			})
			if err != nil {
				return err
			}
			if int(n)-len(victims) >= max {
				return ErrMCPClientsFull
			}
			ids := make([]string, len(victims))
			for i, v := range victims {
				ids[i] = v.ID
			}
			if _, err := tx.mcpClients.DeleteWhere(ctx, ablage.In("id", ids...)); err != nil {
				return err
			}
		}
		return tx.mcpClients.Create(ctx, &mcpClientRec{ID: c.ID, Kind: c.Kind, Name: c.Name, RedirectURIs: c.RedirectURIs,
			Created: sec(c.Created), Fetched: secOrZero(c.Fetched)})
	})
}

// CreateMCPGrant stores a pending grant with its code (the code's hash and
// expiry). A mailbox has at most max grants, pending ones included
// (ErrMCPGrantsFull). g.ID is set.
func (s *Store) CreateMCPGrant(ctx context.Context, g *MCPGrant, codeHash string, codeExpires time.Time, max int) error {
	if err := checkID(g.StorageID); err != nil {
		return err
	}
	return s.write(ctx, func(tx *repos, _ *changes) error {
		n, err := tx.mcpGrants.Count(ctx, ablage.Eq("storage_id", g.StorageID))
		if err != nil {
			return err
		}
		if int(n) >= max {
			return ErrMCPGrantsFull
		}
		r := mcpGrantRec{ClientID: g.ClientID, StorageID: g.StorageID, Credential: g.Credential, Rights: g.Rights,
			Name: g.Name, SelfReported: g.SelfReported, Host: g.Host, RedirectURI: g.RedirectURI, RedirectSet: g.RedirectGiven, Challenge: g.Challenge,
			Resource: g.Resource, Created: sec(g.Created)}
		if err := tx.mcpGrants.Create(ctx, &r); err != nil {
			return err
		}
		g.ID = r.ID
		return tx.mcpTokens.Create(ctx, &mcpTokenRec{ID: codeHash, Kind: mcpCode, GrantID: r.ID, Expires: codeExpires.UTC()})
	})
}

// RedeemMCPCode exchanges a code for tokens. check sees the pending grant
// (client, redirect address, PKCE, resource); if it fails, the grant is
// deleted and its error returned: a code is used once, whatever happens.
// A code used before ends its grant (ErrMCPReused); an unknown or expired
// one is ErrMCPInvalid. On success the grant is active and its program
// marked as authorised.
func (s *Store) RedeemMCPCode(ctx context.Context, codeHash string, now time.Time, check func(MCPGrant) error, t MCPTokens) (MCPGrant, error) {
	var out MCPGrant
	var fail error
	err := s.write(ctx, func(tx *repos, _ *changes) error {
		fail = nil
		code, err := tx.mcpTokens.Get(ctx, codeHash)
		if errors.Is(err, ablage.ErrNotFound) || err == nil && code.Kind != mcpCode {
			fail = ErrMCPInvalid
			return nil
		}
		if err != nil {
			return err
		}
		g, err := tx.mcpGrants.Get(ctx, code.GrantID)
		if err != nil {
			return err
		}
		if !code.UsedAt.IsZero() || g.Active {
			out, fail = g.grant(), ErrMCPReused
			return tx.mcpGrants.Delete(ctx, g.ID)
		}
		if !now.Before(code.Expires) {
			fail = ErrMCPInvalid
			return tx.mcpGrants.Delete(ctx, g.ID)
		}
		if err := check(g.grant()); err != nil {
			fail = err
			return tx.mcpGrants.Delete(ctx, g.ID)
		}
		if err := tx.mcpTokens.Patch(ctx, code.ID, ablage.Row{"used_at": now.UTC()}); err != nil {
			return err
		}
		if err := tx.mcpGrants.Patch(ctx, g.ID, ablage.Row{"active": true}); err != nil {
			return err
		}
		if _, err := tx.mcpClients.UpdateWhere(ctx, ablage.Eq("id", g.ClientID), ablage.Row{"authorised": sec(now), "used": sec(now)}); err != nil {
			return err
		}
		if err := createTokens(ctx, tx, g.ID, "", t); err != nil {
			return err
		}
		g.Active = true
		out = g.grant()
		return nil
	})
	if err != nil {
		return MCPGrant{}, err
	}
	return out, fail
}

func createTokens(ctx context.Context, tx *repos, grant, parent string, t MCPTokens) error {
	if err := tx.mcpTokens.Create(ctx, &mcpTokenRec{ID: t.Access, Kind: mcpAccess, GrantID: grant, Parent: parent, Expires: t.AccessExpires.UTC()}); err != nil {
		return err
	}
	return tx.mcpTokens.Create(ctx, &mcpTokenRec{ID: t.Refresh, Kind: mcpRefresh, GrantID: grant, Parent: parent, Expires: t.RefreshExpires.UTC()})
}

// RefreshMCPToken exchanges a refresh token for new tokens. Refresh tokens
// rotate: one used before is accepted once more within grace of its first
// use (programs refresh concurrently, and the answer to the first may have
// been lost). That second use revokes the tokens the first one issued, so
// only one chain lives on; it fails instead (ending the grant) when the
// first chain was refreshed already. A third use, a use after the grace,
// or any use of a revoked token ends the grant (ErrMCPReused).
// check sees the grant (client, still valid); when it fails, its error is
// returned and nothing changes. The grant is returned with ErrMCPReused
// and check's errors too.
func (s *Store) RefreshMCPToken(ctx context.Context, refreshHash string, now time.Time, grace time.Duration, check func(MCPGrant) error, t MCPTokens) (MCPGrant, error) {
	var out MCPGrant
	var fail error
	err := s.write(ctx, func(tx *repos, _ *changes) error {
		fail = nil
		rt, err := tx.mcpTokens.Get(ctx, refreshHash)
		if errors.Is(err, ablage.ErrNotFound) || err == nil && (rt.Kind != mcpRefresh || !now.Before(rt.Expires)) {
			fail = ErrMCPInvalid
			return nil
		}
		if err != nil {
			return err
		}
		g, err := tx.mcpGrants.Get(ctx, rt.GrantID)
		if err != nil {
			return err
		}
		out = g.grant()
		if err := check(out); err != nil {
			fail = err
			return nil
		}
		reused := func() error {
			fail = ErrMCPReused
			return tx.mcpGrants.Delete(ctx, g.ID)
		}
		switch {
		case rt.Revoked:
			return reused()
		case rt.UsedAt.IsZero():
			if err := tx.mcpTokens.Patch(ctx, rt.ID, ablage.Row{"used_at": now.UTC()}); err != nil {
				return err
			}
		case rt.GraceUsed || now.Sub(rt.UsedAt) > grace:
			return reused()
		default:
			// The second use within the grace: the first use's tokens lose,
			// unless their chain went on already.
			children, err := tx.mcpTokens.Find(ctx, ablage.Query{Where: ablage.Eq("parent", rt.ID)})
			if err != nil {
				return err
			}
			for _, ch := range children {
				if ch.Kind == mcpRefresh && !ch.UsedAt.IsZero() {
					return reused()
				}
			}
			if _, err := tx.mcpTokens.UpdateWhere(ctx, ablage.Eq("parent", rt.ID), ablage.Row{"revoked": true}); err != nil {
				return err
			}
			if err := tx.mcpTokens.Patch(ctx, rt.ID, ablage.Row{"grace_used": true}); err != nil {
				return err
			}
		}
		if err := tx.mcpGrants.Patch(ctx, g.ID, ablage.Row{"used": sec(now)}); err != nil {
			return err
		}
		if _, err := tx.mcpClients.UpdateWhere(ctx, ablage.Eq("id", g.ClientID), ablage.Row{"used": sec(now)}); err != nil {
			return err
		}
		if err := createTokens(ctx, tx, g.ID, rt.ID, t); err != nil {
			return err
		}
		g.Used = sec(now)
		out = g.grant()
		return nil
	})
	if err != nil {
		return MCPGrant{}, err
	}
	return out, fail
}

// MCPAccess returns the active grant of an access token that has not
// expired. A revoked token (of a chain that lost against a concurrent
// refresh) ends its grant: the grant is returned with ErrMCPReused.
func (s *Store) MCPAccess(ctx context.Context, accessHash string, now time.Time) (MCPGrant, bool, error) {
	t, err := s.r.mcpTokens.Get(ctx, accessHash)
	if errors.Is(err, ablage.ErrNotFound) || err == nil && (t.Kind != mcpAccess || !now.Before(t.Expires)) {
		return MCPGrant{}, false, nil
	}
	if err != nil {
		return MCPGrant{}, false, err
	}
	g, err := s.r.mcpGrants.Get(ctx, t.GrantID)
	if errors.Is(err, ablage.ErrNotFound) || err == nil && !g.Active {
		return MCPGrant{}, false, nil
	}
	if err != nil {
		return MCPGrant{}, false, err
	}
	if t.Revoked {
		if err := s.write(ctx, func(tx *repos, _ *changes) error {
			_, err := tx.mcpGrants.DeleteWhere(ctx, ablage.Eq("id", g.ID))
			return err
		}); err != nil {
			return MCPGrant{}, false, err
		}
		return g.grant(), false, ErrMCPReused
	}
	return g.grant(), true, nil
}

// TouchMCPGrant records that a grant (and its program) was used.
func (s *Store) TouchMCPGrant(ctx context.Context, id string, at time.Time) error {
	return s.write(ctx, func(tx *repos, _ *changes) error {
		g, err := tx.mcpGrants.Get(ctx, id)
		if errors.Is(err, ablage.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := tx.mcpGrants.Patch(ctx, id, ablage.Row{"used": sec(at)}); err != nil {
			return err
		}
		_, err = tx.mcpClients.UpdateWhere(ctx, ablage.Eq("id", g.ClientID), ablage.Row{"used": sec(at)})
		return err
	})
}

// MCPGrants returns the active grants of a mailbox, oldest first.
func (s *Store) MCPGrants(ctx context.Context, storageID string) ([]MCPGrant, error) {
	list, err := s.r.mcpGrants.Find(ctx, ablage.Query{
		Where:   ablage.And(ablage.Eq("storage_id", storageID), ablage.Eq("active", true)),
		OrderBy: []ablage.Order{ablage.Asc("created")},
	})
	if err != nil {
		return nil, err
	}
	out := make([]MCPGrant, len(list))
	for i, r := range list {
		out[i] = r.grant()
	}
	return out, nil
}

// DeleteMCPGrant ends a grant of the mailbox, with its tokens. ok is false
// when the mailbox has no such grant.
func (s *Store) DeleteMCPGrant(ctx context.Context, storageID, id string) (g MCPGrant, ok bool, err error) {
	err = s.write(ctx, func(tx *repos, _ *changes) error {
		r, err := tx.mcpGrants.Get(ctx, id)
		if errors.Is(err, ablage.ErrNotFound) || err == nil && r.StorageID != storageID {
			ok = false
			return nil
		}
		if err != nil {
			return err
		}
		g, ok = r.grant(), true
		return tx.mcpGrants.Delete(ctx, id)
	})
	return g, ok, err
}

// RevokeMCPToken handles a program revoking its own token (RFC 7009): a
// refresh token ends the whole grant (ended is then its grant), an access
// token only itself. Tokens of other programs are left alone.
func (s *Store) RevokeMCPToken(ctx context.Context, hash, clientID string) (ended MCPGrant, ok bool, err error) {
	err = s.write(ctx, func(tx *repos, _ *changes) error {
		t, err := tx.mcpTokens.Get(ctx, hash)
		if errors.Is(err, ablage.ErrNotFound) || err == nil && t.Kind == mcpCode {
			return nil
		}
		if err != nil {
			return err
		}
		g, err := tx.mcpGrants.Get(ctx, t.GrantID)
		if err != nil {
			return err
		}
		if g.ClientID != clientID {
			return nil
		}
		if t.Kind == mcpAccess {
			return tx.mcpTokens.Delete(ctx, t.ID)
		}
		ended, ok = g.grant(), g.Active
		return tx.mcpGrants.Delete(ctx, g.ID)
	})
	return ended, ok, err
}

// PruneMCP deletes expired codes and tokens, grants still pending that
// were created before pendingBefore, grants keep says no to (returned, for
// events), and programs neither used nor created since unusedBefore.
func (s *Store) PruneMCP(ctx context.Context, now, pendingBefore, unusedBefore time.Time, keep func(MCPGrant) bool) ([]MCPGrant, error) {
	var ended []MCPGrant
	err := s.write(ctx, func(tx *repos, _ *changes) error {
		ended = nil
		if _, err := tx.mcpTokens.DeleteWhere(ctx, ablage.Lte("expires", now.UTC())); err != nil {
			return err
		}
		if _, err := tx.mcpGrants.DeleteWhere(ctx, ablage.And(ablage.Eq("active", false), ablage.Lt("created", sec(pendingBefore)))); err != nil {
			return err
		}
		list, err := tx.mcpGrants.Find(ctx, ablage.Query{Where: ablage.Eq("active", true)})
		if err != nil {
			return err
		}
		var drop []string
		for _, r := range list {
			if g := r.grant(); !keep(g) {
				drop = append(drop, r.ID)
				ended = append(ended, g)
			}
		}
		for len(drop) > 0 {
			n := min(len(drop), 500)
			if _, err := tx.mcpGrants.DeleteWhere(ctx, ablage.In("id", drop[:n]...)); err != nil {
				return err
			}
			drop = drop[n:]
		}
		// A program in use refreshes at least every 30 days (the life of a
		// refresh token); one that did not has no working grant left.
		u := sec(unusedBefore)
		_, err = tx.mcpClients.DeleteWhere(ctx, ablage.And(ablage.Lt("created", u),
			ablage.Or(ablage.Eq("used", time.Time{}), ablage.Lt("used", u))))
		return err
	})
	return ended, err
}
