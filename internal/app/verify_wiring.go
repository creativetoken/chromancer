package app

import (
	"fmt"
	"os"
	"strings"

	"github.com/creativetoken/chromancer/internal/verify"
)

// LoginHint ties the agentbrowser login account to the email/phone it signs in
// with, so the verify chain can resolve a mailbox for a login account that has
// no explicit entry in the resources config (its login email is matched against
// the mailboxes' alias addresses). A nil hint keeps the resources-only
// behaviour.
type LoginHint struct {
	Account string
	Email   string
}

// BuildVerifyChain assembles the automatic verification providers from the
// operator's resources: TOTP (per account+target), Twilio SMS and Gmail IMAP.
// Secrets are read from the environment by the names the resources declare.
// login, when non-nil, lets the current login account resolve to a mailbox by
// its login email even if it is not a named account in the resources config.
func (a *App) BuildVerifyChain(res *verify.Resources, claims *verify.ClaimStore, login *LoginHint) verify.Provider {
	if claims == nil {
		claims = verify.NewClaimStore()
	}
	// emailFor returns the address to receive verification mail for an account:
	// its resources entry if present, else the current login account's email.
	emailFor := func(account string) string {
		if acc, ok := res.AccountByID(account); ok {
			if e := acc.ResolveEmail(); e != "" {
				return e
			}
		}
		if login != nil && login.Account == account {
			return login.Email
		}
		return ""
	}
	numberFor := func(account string) string {
		acc, ok := res.AccountByID(account)
		if !ok || acc.Phone == "" {
			return ""
		}
		ph, ok := res.PhoneByID(acc.Phone)
		if !ok {
			return ""
		}
		return ph.Resolve()
	}
	twilio := &verify.TwilioProvider{
		AccountSID: os.Getenv(res.Twilio.AccountSIDEnv),
		AuthToken:  os.Getenv(res.Twilio.AuthTokenEnv),
		Poll:       res.PollInterval(),
		Claims:     claims,
		NumberFor:  numberFor,
	}

	imap := &verify.IMAPProvider{
		Claims: claims,
		Resolve: func(account string) (string, verify.MailboxDef, bool) {
			email := emailFor(account)
			if email == "" {
				return "", verify.MailboxDef{}, false
			}
			mb, ok := res.MailboxForAddress(email)
			if !ok || mb.IsHuntMail() {
				return "", verify.MailboxDef{}, false
			}
			def := verify.MailboxDef{ID: mb.ID, Host: mb.Host, Port: mb.Port, Auth: mb.AuthMode(), User: os.Getenv(mb.UsernameEnv)}
			if mb.AuthMode() == verify.AuthOAuth2 {
				def.AccessToken = a.AccessTokenFunc(*mb)
			} else {
				def.Pass = os.Getenv(mb.PasswordEnv)
			}
			return email, def, true
		},
	}

	// HuntMail: an HTTP catch-all inbox (no IMAP). Build it only when the resources
	// declare a huntmail mailbox; its URL/key come from the env names it names.
	var huntMB *verify.Mailbox
	for i := range res.Mailboxes {
		if res.Mailboxes[i].IsHuntMail() {
			huntMB = &res.Mailboxes[i]
			break
		}
	}
	var hunt *verify.HuntMailProvider
	if huntMB != nil {
		hunt = &verify.HuntMailProvider{
			Claims:  claims,
			BaseURL: os.Getenv(huntMB.URLEnv),
			APIKey:  os.Getenv(huntMB.APIKeyEnv),
			Resolve: func(account string) (verify.HuntQuery, bool) {
				email := emailFor(account)
				if email == "" {
					return verify.HuntQuery{}, false
				}
				mb, ok := res.MailboxForAddress(email)
				if !ok || !mb.IsHuntMail() {
					return verify.HuntQuery{}, false
				}
				catchAll := mb.ResolveCatchAll()
				if catchAll == "" {
					return verify.HuntQuery{}, false
				}
				aliasDom := domainOf(email)
				// Mail delivered straight to the inbox domain: match the alias as the
				// envelope recipient. A platform alias (HackerOne/Bugcrowd) forwarded
				// into the catch-all: match to=catch-all, narrow by the alias in the
				// To header, and require the relay's DKIM-signed sender domain so mail
				// sent straight to the catch-all by anyone else is excluded.
				if aliasDom != "" && aliasDom == domainOf(catchAll) {
					return verify.HuntQuery{To: email}, true
				}
				return verify.HuntQuery{To: catchAll, Q: email, FromDomain: aliasDom}, true
			},
		}
	}

	totp := &verify.TOTPProvider{
		SeedForTarget: func(account, target string) string {
			acc, ok := res.AccountByID(account)
			if !ok {
				return ""
			}
			for _, t := range acc.TOTP {
				if target == "" || t.Target == target || strings.Contains(target, t.Target) {
					return os.Getenv(t.SecretEnv)
				}
			}
			return ""
		},
	}

	// AGENTBROWSER_VERIFY_DEBUG prints a per-folder funnel (counts only, no
	// addresses/subjects/codes) so a timed-out email test shows which stage drops
	// the message: fetched -> aliasMatched -> newer -> extracted.
	if os.Getenv("AGENTBROWSER_VERIFY_DEBUG") != "" {
		imap.OnScan = func(folder string, fetched, aliasMatched, newer, claimed, extracted int) {
			fmt.Fprintf(os.Stderr,
				"[verify] folder=%s fetched=%d aliasMatched=%d newer=%d alreadyClaimed=%d extracted=%d\n",
				folder, fetched, aliasMatched, newer, claimed, extracted)
		}
		imap.OnFetchError = func(folder string, err error) {
			fmt.Fprintf(os.Stderr, "[verify] folder=%s FETCH ERROR: %v\n", folder, err)
		}
		if hunt != nil {
			hunt.OnScan = func(matched, claimed, extracted int) {
				fmt.Fprintf(os.Stderr, "[verify] huntmail matched=%d alreadyClaimed=%d extracted=%d\n", matched, claimed, extracted)
			}
			hunt.OnFetchError = func(err error) {
				fmt.Fprintf(os.Stderr, "[verify] huntmail FETCH ERROR: %v\n", err)
			}
		}
	}

	// TOTP first (instant), then the inbox providers. Include an email provider
	// only for a configured mailbox kind: a HuntMail-only resources config wires
	// HuntMail and no Gmail/IMAP, and vice versa.
	chain := verify.Chain{totp, twilio}
	if hunt != nil {
		chain = append(chain, hunt)
	}
	hasIMAP := false
	for i := range res.Mailboxes {
		if !res.Mailboxes[i].IsHuntMail() {
			hasIMAP = true
			break
		}
	}
	if hasIMAP {
		chain = append(chain, imap)
	}
	return chain
}

// domainOf returns the lowercased domain part of an email address ("" if none).
func domainOf(addr string) string {
	addr = strings.ToLower(strings.TrimSpace(addr))
	if i := strings.LastIndexByte(addr, '@'); i >= 0 {
		return addr[i+1:]
	}
	return ""
}
