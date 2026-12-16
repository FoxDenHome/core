package oauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/shared"
	"github.com/aohorodnyk/mimeheader"
	"golang.org/x/oauth2"
)

func ListenAndServe() {
	var err error

	cfg := config.GetConfig()

	radiusPasswordExpiry, err = time.ParseDuration(string(cfg.Radius.PasswordExpiry))
	if err != nil {
		log.Fatalf("Failed to parse RADIUS password_expiry: %v", err)
	}

	oauthAuthorizations = make(map[string]*config.OAuthUserInfo)
	oauthVerifierMap = make(map[string]*oauthVerifier)

	oauthUserInfoUrl = string(cfg.OAuth.UserInfoURL)

	oauthConfig = &oauth2.Config{
		ClientID:     string(cfg.OAuth.ClientID),
		ClientSecret: string(cfg.OAuth.ClientSecret),
		Scopes:       cfg.OAuth.Scopes,
		Endpoint: oauth2.Endpoint{
			AuthURL:  string(cfg.OAuth.AuthURL),
			TokenURL: string(cfg.OAuth.TokenURL),
		},
		RedirectURL: string(cfg.OAuth.RedirectURL),
	}

	go loopOauthMaintenance()

	http.HandleFunc("/{$}", handleLogin)
	http.HandleFunc("/index.htm", handleLogin)
	http.HandleFunc("/index.html", handleLogin)
	http.HandleFunc("/login", handleLogin)
	http.HandleFunc("/redirect", handleRedirect)
	http.HandleFunc("/rendertest", handleRenderTest)
	if handler := kerberosHandler(cfg); handler != nil {
		http.Handle("/api/credentials", handler)
	}
	http.Handle("/", http.FileServerFS(webHttpFs))
	log.Printf("Starting OAuth server on %s", cfg.OAuth.ServerAddr)

	oauthTLSCertFilename = cfg.OAuth.TLS.CertFile
	tlsKey := cfg.OAuth.TLS.KeyFile
	if oauthTLSCertFilename != "" && tlsKey != "" {
		oauthTLSLoadTime = time.Now()
		err = http.ListenAndServeTLS(string(cfg.OAuth.ServerAddr), oauthTLSCertFilename, tlsKey, nil)
	} else {
		oauthTLSCertFilename = ""
		err = http.ListenAndServe(string(cfg.OAuth.ServerAddr), nil)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func handleRedirect(wr http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")

	oauthVerifierLock.Lock()
	verifierEntry := oauthVerifierMap[state]
	delete(oauthVerifierMap, state)
	oauthVerifierLock.Unlock()

	if verifierEntry == nil || verifierEntry.expiry.Before(time.Now()) {
		handleLogin(wr, r)
		return
	}

	tok, err := oauthConfig.Exchange(r.Context(), code, oauth2.VerifierOption(verifierEntry.Verifier))
	if err != nil {
		http.Error(wr, "Failed to exchange token: "+err.Error(), http.StatusBadRequest)
		return
	}

	client := oauthConfig.Client(r.Context(), tok)
	userInfoResp, err := client.Get(oauthUserInfoUrl)
	if err == nil && (userInfoResp.StatusCode < 200 || userInfoResp.StatusCode >= 300) {
		err = fmt.Errorf("http error %d (%s)", userInfoResp.StatusCode, userInfoResp.Status)
	}
	if err != nil {
		http.Error(wr, "Failed to get userinfo", http.StatusInternalServerError)
		log.Printf("Failed to get userinfo: %v", err)
		return
	}

	userInfo := &config.OAuthUserInfo{}
	jsonDecoder := json.NewDecoder(userInfoResp.Body)
	err = jsonDecoder.Decode(userInfo)
	if err == nil && userInfo.Username == "" {
		err = errors.New("missing username in userinfo")
	}
	if err != nil {
		http.Error(wr, "Failed to unmarshal userinfo", http.StatusInternalServerError)
		log.Printf("Failed to unmarshal userinfo: %v", err)
		return
	}

	renderUserInfo(wr, r, issueCredentials(userInfo))
}

// issueCredentials gives userInfo its RADIUS password: the current one if it
// has not expired, or a new one. Either way it is good for another
// password_expiry.
func issueCredentials(userInfo *config.OAuthUserInfo) *config.OAuthUserInfo {
	oauthAuthMutex.Lock()
	defer oauthAuthMutex.Unlock()

	userInfoOld := getUserInfoForUserNoLock(userInfo.Username)
	if userInfoOld == nil {
		userInfo.Password = shared.StringWithEnv(randomPassword())
	} else {
		userInfo.Password = userInfoOld.Password
	}
	userInfo.Expiry = time.Now().Add(radiusPasswordExpiry)

	oauthAuthorizations[userInfo.Username] = userInfo
	return userInfo
}

func handleRenderTest(wr http.ResponseWriter, r *http.Request) {
	dummyUserInfo := &config.OAuthUserInfo{
		Username: "testuser",
		Password: "testtoken",
		Expiry:   time.Now().Add(radiusPasswordExpiry),
	}
	renderUserInfo(wr, r, dummyUserInfo)
}

func renderUserInfo(wr http.ResponseWriter, r *http.Request, userInfo *config.OAuthUserInfo) {
	if userInfo == nil {
		http.Error(wr, "Not found", http.StatusNotFound)
		return
	}

	accept := mimeheader.ParseAcceptHeader(r.Header.Get("Accept"))
	_, mimeType, _ := accept.Negotiate([]string{"text/html", "application/json"}, "text/html")

	switch mimeType {
	case "application/json":
		wr.Header().Set("Content-Type", "application/json")
		marshaler := json.NewEncoder(wr)
		err := marshaler.Encode(&serializedUserInfo{
			Username: userInfo.Username,
			Password: string(userInfo.Password),
			Expiry:   userInfo.Expiry.Format(shared.TimeMachineReadable),
		})
		if err != nil {
			http.Error(wr, "Failed to marshal userinfo", http.StatusInternalServerError)
			log.Printf("Failed to marshal userinfo: %v", err)
		}
	case "text/html":
		fallthrough
	default:
		wr.Header().Set("Content-Type", "text/html")
		RenderTemplate(wr, r, "credentials.html", userInfo)
	}
}

func handleLogin(wr http.ResponseWriter, r *http.Request) {
	state := randomPassword()

	verifier := oauth2.GenerateVerifier()
	oauthVerifierLock.Lock()
	oauthVerifierMap[state] = &oauthVerifier{
		Verifier: verifier,
		expiry:   time.Now().Add(5 * time.Minute),
	}
	oauthVerifierLock.Unlock()

	// Redirect user to consent page to ask for permission
	// for the scopes specified above.
	url := oauthConfig.AuthCodeURL(state, oauth2.AccessTypeOnline, oauth2.S256ChallengeOption(verifier))
	http.Redirect(wr, r, url, http.StatusFound)
}

func shutdownIfNewTLSCert() {
	if oauthTLSCertFilename == "" {
		return
	}

	stat, err := os.Stat(oauthTLSCertFilename)
	if err != nil {
		log.Fatalf("Failed to stat TLS cert: %v", err)
	}

	if stat.ModTime().After(oauthTLSLoadTime) {
		log.Printf("New TLS cert detected, restarting")
		os.Exit(0)
	}
}
