package api

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/J2026-dev/auto_backup/internal/master/db"
)

const (
	sessionCookieName  = "session"
	sessionTokenPrefix = "ss_"
	sessionMaxAge      = 7 * 24 * 60 * 60
)

var nowFunc = time.Now

var sessionTTL = time.Duration(sessionMaxAge) * time.Second

var tokenGenerator = generateTokenWithError

func setTokenGeneratorForTest(generator func(string) (string, error)) func() {
	previous := tokenGenerator
	tokenGenerator = generator
	return func() {
		tokenGenerator = previous
	}
}

type Session struct {
	UserID   string
	Username string
	CreateAt time.Time
}

type SessionStore struct {
	// Serialize password changes with credential verification and session creation.
	credentialsMu sync.RWMutex
	mu            sync.RWMutex
	sessions      map[string]*Session
}

func NewSessionStore() *SessionStore {
	return &SessionStore{
		sessions: make(map[string]*Session),
	}
}

func (s *SessionStore) Create(session *Session) string {
	token := generateToken(sessionTokenPrefix)
	s.store(token, session)
	return token
}

func (s *SessionStore) createWithError(session *Session) (string, error) {
	token, err := generateTokenWithError(sessionTokenPrefix)
	if err != nil {
		return "", err
	}

	s.store(token, session)
	return token, nil
}

func (s *SessionStore) store(token string, session *Session) {
	stored := *session
	if stored.CreateAt.IsZero() {
		stored.CreateAt = nowFunc()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for key, v := range s.sessions {
		if sessionExpired(v) {
			delete(s.sessions, key)
		}
	}
	s.sessions[token] = &stored
}

func (s *SessionStore) Get(token string) (*Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	session, ok := s.sessions[token]
	if !ok {
		return nil, false
	}

	if sessionExpired(session) {
		delete(s.sessions, token)
		return nil, false
	}

	clone := *session
	return &clone, true
}

func (s *SessionStore) Delete(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.sessions, token)
}

func (s *SessionStore) deleteForUser(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, session := range s.sessions {
		if session.UserID == id {
			delete(s.sessions, key)
		}
	}
}

func generateToken(prefix string) string {
	token, err := generateTokenWithError(prefix)
	if err != nil {
		panic(fmt.Errorf("generate token: %w", err))
	}
	return token
}

func generateTokenWithError(prefix string) (string, error) {
	tokenBytes := make([]byte, 24)
	if _, err := io.ReadFull(rand.Reader, tokenBytes); err != nil {
		return "", err
	}

	return prefix + hex.EncodeToString(tokenBytes), nil
}

type AuthHandler struct {
	DB           *db.Database
	Sessions     *SessionStore
	initMu       sync.Mutex
	bootstrap    [32]byte
	bootstrapErr error
}

func NewAuthHandler(database *db.Database) *AuthHandler {
	h := &AuthHandler{
		DB:       database,
		Sessions: NewSessionStore(),
	}
	h.bootstrapErr = h.prepareBootstrap()
	return h
}

func (h *AuthHandler) CheckInit(c *gin.Context) {
	count, err := h.userCount()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "database error"})
		return
	}

	data := gin.H{
		"initialized":   count > 0,
		"authenticated": false,
	}
	if token, err := c.Cookie(sessionCookieName); err == nil {
		if session, ok := h.Sessions.Get(token); ok {
			data["authenticated"] = true
			data["username"] = session.Username
			data["csrf_token"] = csrfToken(token)
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":   true,
		"data": data,
	})
}

func (h *AuthHandler) InitSetup(c *gin.Context) {
	h.initMu.Lock()
	defer h.initMu.Unlock()

	count, err := h.userCount()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "database error"})
		return
	}
	if count > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "system already initialized"})
		return
	}

	var request initRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "invalid request"})
		return
	}

	if !validNewPassword(request.Password) || strings.TrimSpace(request.Username) == "" {
		writeErrorResponse(c, http.StatusBadRequest, "password must be 12 to 72 bytes and username cannot be blank")
		return
	}
	if h.bootstrapErr != nil {
		writeErrorResponse(c, http.StatusServiceUnavailable, "bootstrap token unavailable; check the data directory")
		return
	}
	digest := sha256.Sum256([]byte(request.BootstrapToken))
	if request.BootstrapToken == "" || subtle.ConstantTimeCompare(digest[:], h.bootstrap[:]) != 1 {
		writeErrorResponse(c, http.StatusForbidden, "invalid bootstrap token")
		return
	}
	passwordHash, err := bcrypt.GenerateFromPassword([]byte(request.Password), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "password hashing failed"})
		return
	}

	user := db.User{
		Username:     request.Username,
		PasswordHash: string(passwordHash),
	}
	if err := h.DB.DB.Create(&user).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "database error"})
		return
	}

	h.bootstrap = [32]byte{}
	_ = os.Remove(filepath.Join(h.DB.DataDir, "bootstrap.token"))
	if err := h.createSessionCookie(c, &user); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "session creation failed"})
		return
	}
	c.JSON(http.StatusOK, authUserResponse(user.Username, c.GetString("csrf_token")))
}

func (h *AuthHandler) Login(c *gin.Context) {
	var request loginRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "invalid request"})
		return
	}

	if len(request.Password) > 72 {
		writeErrorResponse(c, http.StatusUnauthorized, "invalid credentials")
		return
	}
	h.Sessions.credentialsMu.RLock()
	defer h.Sessions.credentialsMu.RUnlock()
	var user db.User
	if err := h.DB.DB.First(&user, "username = ?", request.Username).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Spend the same bcrypt work for unknown users as for existing ones.
			_, _ = bcrypt.GenerateFromPassword([]byte(request.Password), bcrypt.DefaultCost)
			c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "invalid credentials"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "database error"})
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(request.Password)); err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"ok": false, "error": "invalid credentials"})
		return
	}

	if err := h.createSessionCookie(c, &user); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "session creation failed"})
		return
	}
	c.JSON(http.StatusOK, authUserResponse(user.Username, c.GetString("csrf_token")))
}

func (h *AuthHandler) Logout(c *gin.Context) {
	if token, err := c.Cookie(sessionCookieName); err == nil {
		h.Sessions.Delete(token)
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   requestIsSecure(c.Request),
	})
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

type initRequest struct {
	Username       string `json:"username" binding:"required"`
	Password       string `json:"password" binding:"required"`
	BootstrapToken string `json:"bootstrap_token"`
}

type loginRequest struct {
	Username string `json:"username" binding:"required"`
	Password string `json:"password" binding:"required"`
}

func (h *AuthHandler) createSessionCookie(c *gin.Context, user *db.User) error {
	token, err := h.Sessions.createWithError(&Session{
		UserID:   user.ID,
		Username: user.Username,
	})
	if err != nil {
		return err
	}

	c.Set("csrf_token", csrfToken(token))
	cookie := &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   sessionMaxAge,
		Expires:  nowFunc().Add(sessionTTL),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   requestIsSecure(c.Request),
	}
	http.SetCookie(c.Writer, cookie)
	return nil
}

func authUserResponse(username, csrf string) gin.H {
	return gin.H{
		"ok": true,
		"data": gin.H{
			"username":   username,
			"csrf_token": csrf,
		},
	}
}

func (h *AuthHandler) userCount() (int64, error) {
	var count int64
	if err := h.DB.DB.Model(&db.User{}).Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

func sessionExpired(session *Session) bool {
	if session == nil || session.CreateAt.IsZero() {
		return false
	}

	return nowFunc().Sub(session.CreateAt) >= sessionTTL
}
