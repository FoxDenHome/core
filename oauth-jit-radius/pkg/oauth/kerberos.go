package oauth

import (
	"log"
	"net/http"
	"strings"

	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"github.com/jcmturner/goidentity/v6"
	"github.com/jcmturner/gokrb5/v8/keytab"
	"github.com/jcmturner/gokrb5/v8/service"
	"github.com/jcmturner/gokrb5/v8/spnego"
)

// kerberosHandler serves credentials to clients authenticating with a
// Kerberos ticket (SPNEGO), or returns nil when no keytab is configured.
func kerberosHandler(cfg *config.Config) http.Handler {
	krb := cfg.Kerberos
	if krb.Keytab == "" {
		return nil
	}
	kt, err := keytab.Load(string(krb.Keytab))
	if err != nil {
		log.Fatalf("Failed to load Kerberos keytab: %v", err)
	}
	log.Printf("Serving credentials to Kerberos principals of %s as %s", krb.Realm, krb.Principal)
	return spnego.SPNEGOKRB5Authenticate(http.HandlerFunc(handleKerberosCredentials), kt, kerberosSettings(krb.Principal)...)
}

func kerberosSettings(principal string) []func(*service.Settings) {
	return []func(*service.Settings){
		service.KeytabPrincipal(principal),
		// Groups come from the config. An MIT KDC's PAC lacks the Windows
		// logon info gokrb5 insists on, so decoding it would fail.
		service.DecodePAC(false),
		service.Logger(log.Default()),
	}
}

func handleKerberosCredentials(wr http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(wr, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	userInfo := kerberosUserInfo(goidentity.FromHTTPRequestContext(r))
	if userInfo == nil || userInfo.GetAccessLevel() == config.ACCESS_LEVEL_NONE {
		http.Error(wr, "Forbidden", http.StatusForbidden)
		return
	}
	renderUserInfo(wr, r, issueCredentials(userInfo))
}

// kerberosUserInfo maps a user principal of our realm to a user, with the
// groups the configuration lists for them. Service principals (with an
// instance) and unknown users get nil.
func kerberosUserInfo(id goidentity.Identity) *config.OAuthUserInfo {
	if id == nil || !id.Authenticated() {
		return nil
	}
	krb := config.GetConfig().Kerberos
	name := id.UserName()
	if !strings.EqualFold(id.Domain(), krb.Realm) || name == "" || strings.Contains(name, "/") {
		return nil
	}
	groups, ok := krb.Groups[name]
	if !ok {
		return nil
	}
	return &config.OAuthUserInfo{Username: name, Groups: groups}
}
