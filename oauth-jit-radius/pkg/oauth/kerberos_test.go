package oauth

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"github.com/jcmturner/gofork/encoding/asn1"
	"github.com/jcmturner/gokrb5/v8/asn1tools"
	"github.com/jcmturner/gokrb5/v8/client"
	krbconfig "github.com/jcmturner/gokrb5/v8/config"
	"github.com/jcmturner/gokrb5/v8/crypto"
	"github.com/jcmturner/gokrb5/v8/iana"
	"github.com/jcmturner/gokrb5/v8/iana/adtype"
	"github.com/jcmturner/gokrb5/v8/iana/asnAppTag"
	"github.com/jcmturner/gokrb5/v8/iana/etypeID"
	"github.com/jcmturner/gokrb5/v8/iana/keyusage"
	"github.com/jcmturner/gokrb5/v8/iana/nametype"
	"github.com/jcmturner/gokrb5/v8/keytab"
	"github.com/jcmturner/gokrb5/v8/messages"
	"github.com/jcmturner/gokrb5/v8/spnego"
	"github.com/jcmturner/gokrb5/v8/types"
)

const (
	testRealm = "EXAMPLE.COM"
	testSPN   = "HTTP/radius.example.com"
)

// kerberosTestServer serves /api/credentials like ListenAndServe does,
// with a keytab for testSPN.
func kerberosTestServer(t *testing.T) (*httptest.Server, *keytab.Keytab) {
	t.Helper()
	cfg := &config.Config{}
	cfg.OAuth.AdminGroup = "superadmins"
	cfg.Kerberos.Principal = testSPN
	cfg.Kerberos.Realm = testRealm
	cfg.Kerberos.Groups = map[string][]string{
		"admin":  {"login-users", "superadmins"},
		"viewer": {"login-users"},
	}
	config.SetConfig(cfg)
	radiusPasswordExpiry = time.Hour
	oauthAuthorizations = map[string]*config.OAuthUserInfo{}

	kt := keytab.New()
	if err := kt.AddEntry(testSPN, testRealm, "service secret", time.Now(), 1, etypeID.AES256_CTS_HMAC_SHA1_96); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(spnego.SPNEGOKRB5Authenticate(
		http.HandlerFunc(handleKerberosCredentials), kt, kerberosSettings(testSPN)...,
	))
	t.Cleanup(srv.Close)
	return srv, kt
}

// negotiate builds the Authorization header a client with a ticket for
// testSPN as user@realm would send.
func negotiate(t *testing.T, kt *keytab.Keytab, user, realm string) string {
	t.Helper()
	now := time.Now()
	cname := types.NewPrincipalName(nametype.KRB_NT_PRINCIPAL, user)
	sname := types.NewPrincipalName(nametype.KRB_NT_SRV_INST, testSPN)
	tkt, key := ticketWithPAC(t, kt, cname, realm, sname, now)
	cl := client.NewWithPassword(user, realm, "unused", krbconfig.New())
	init, err := spnego.NewNegTokenInitKRB5(cl, tkt, key)
	if err != nil {
		t.Fatal(err)
	}
	tok := spnego.SPNEGOToken{Init: true, NegTokenInit: init}
	b, err := tok.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return "Negotiate " + base64.StdEncoding.EncodeToString(b)
}

// ticketWithPAC is messages.NewTicket, plus the PAC an MIT KDC adds: one
// without the Windows logon info gokrb5 wants when it decodes PACs.
func ticketWithPAC(t *testing.T, kt *keytab.Keytab, cname types.PrincipalName, crealm string, sname types.PrincipalName, now time.Time) (messages.Ticket, types.EncryptionKey) {
	t.Helper()
	etype, _ := crypto.GetEtype(etypeID.AES256_CTS_HMAC_SHA1_96)
	sessionKey, err := types.GenerateEncryptionKey(etype)
	if err != nil {
		t.Fatal(err)
	}
	emptyPAC := make([]byte, 8) // no buffers, version 0
	pacAD, err := asn1.Marshal(types.AuthorizationData{{ADType: adtype.ADWin2KPAC, ADData: emptyPAC}})
	if err != nil {
		t.Fatal(err)
	}
	etp := messages.EncTicketPart{
		Flags: types.NewKrbFlags(), Key: sessionKey, CRealm: crealm, CName: cname,
		AuthTime: now, StartTime: now, EndTime: now.Add(time.Hour), RenewTill: now.Add(time.Hour),
		AuthorizationData: types.AuthorizationData{{ADType: adtype.ADIfRelevant, ADData: pacAD}},
	}
	b, err := asn1.Marshal(etp)
	if err != nil {
		t.Fatal(err)
	}
	b = asn1tools.AddASNAppTag(b, asnAppTag.EncTicketPart)
	skey, _, err := kt.GetEncryptionKey(sname, testRealm, 1, etypeID.AES256_CTS_HMAC_SHA1_96)
	if err != nil {
		t.Fatal(err)
	}
	ed, err := crypto.GetEncryptedData(b, skey, keyusage.KDC_REP_TICKET, 1)
	if err != nil {
		t.Fatal(err)
	}
	return messages.Ticket{TktVNO: iana.PVNO, Realm: testRealm, SName: sname, EncPart: ed}, sessionKey
}

type credentialsResponse struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Expiry   string `json:"expiry"`
}

func getCredentials(t *testing.T, srv *httptest.Server, auth string) (*http.Response, credentialsResponse) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("Accept", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out credentialsResponse
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
	}
	return resp, out
}

func TestKerberosCredentials(t *testing.T) {
	srv, kt := kerberosTestServer(t)

	resp, first := getCredentials(t, srv, negotiate(t, kt, "admin", testRealm))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin: got %s", resp.Status)
	}
	if first.Username != "admin" || len(first.Password) != 16 || first.Expiry == "" {
		t.Fatalf("admin: got %+v", first)
	}
	info := GetUserInfoForUser("admin", nil)
	if info == nil || string(info.Password) != first.Password || info.GetAccessLevel() != config.ACCESS_LEVEL_ADMIN {
		t.Fatalf("RADIUS does not know the password: %+v", info)
	}

	_, again := getCredentials(t, srv, negotiate(t, kt, "admin", testRealm))
	if again.Password != first.Password {
		t.Fatalf("a second request changed the password")
	}
}

func TestKerberosCredentialsRefused(t *testing.T) {
	srv, kt := kerberosTestServer(t)

	resp, _ := getCredentials(t, srv, "")
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "Negotiate" {
		t.Fatalf("no ticket: got %s, WWW-Authenticate %q", resp.Status, resp.Header.Get("WWW-Authenticate"))
	}

	for _, c := range []struct{ name, user, realm string }{
		{"no admin group", "viewer", testRealm},
		{"unknown user", "stranger", testRealm},
		{"other realm", "admin", "EVIL.EXAMPLE"},
		{"service principal", "admin/host", testRealm},
	} {
		resp, _ := getCredentials(t, srv, negotiate(t, kt, c.user, c.realm))
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: got %s", c.name, resp.Status)
		}
	}
	if len(oauthAuthorizations) != 0 {
		t.Fatalf("refused users got credentials: %v", oauthAuthorizations)
	}
}
