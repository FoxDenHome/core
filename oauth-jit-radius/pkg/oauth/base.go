package oauth

import (
	"crypto/rand"
	"encoding/base64"
	"log"
	"net"
	"sync"
	"time"

	"github.com/FoxDenHome/core/oauth-jit-radius/pkg/config"
	"golang.org/x/oauth2"
)

var oauthConfig *oauth2.Config
var oauthUserInfoUrl string
var radiusPasswordExpiry time.Duration

var oauthAuthMutex sync.RWMutex
var oauthAuthorizations map[string]*config.OAuthUserInfo

var oauthVerifierLock sync.Mutex
var oauthVerifierMap map[string]*oauthVerifier

var oauthTLSCertFilename string
var oauthTLSLoadTime time.Time

type oauthVerifier struct {
	Verifier string
	expiry   time.Time
}

type serializedUserInfo struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Expiry   string `json:"expiry"`
}

func randomPassword() string {
	buff := make([]byte, 12) // 16 after b64
	_, err := rand.Read(buff)
	if err != nil {
		log.Fatalf("Failed to generate random password: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(buff)
}

func getUserInfoForUserNoLock(username string) *config.OAuthUserInfo {
	authInfo, ok := oauthAuthorizations[username]
	if !ok || authInfo.Expiry.Before(time.Now()) {
		return nil
	}

	return authInfo
}

func GetUserInfoForUser(username string, remoteAddr net.Addr) *config.OAuthUserInfo {
	userInfo := config.GetStaticUserInfo(username, remoteAddr)
	if userInfo != nil {
		return userInfo
	}

	oauthAuthMutex.RLock()
	defer oauthAuthMutex.RUnlock()

	return getUserInfoForUserNoLock(username)
}

func cleanupUserInfo() {
	oauthAuthMutex.Lock()
	defer oauthAuthMutex.Unlock()

	for username, authInfo := range oauthAuthorizations {
		if authInfo.Expiry.Before(time.Now()) {
			delete(oauthAuthorizations, username)
		}
	}
}

func cleanupVerifiers() {
	oauthVerifierLock.Lock()
	defer oauthVerifierLock.Unlock()

	for verifier, v := range oauthVerifierMap {
		if v.expiry.Before(time.Now()) {
			delete(oauthVerifierMap, verifier)
		}
	}
}

func loopOauthMaintenance() {
	for {
		time.Sleep(1 * time.Minute)
		shutdownIfNewTLSCert()
		cleanupUserInfo()
		cleanupVerifiers()
	}
}
