package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"Bt1QFM/core/auth"
	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// AuthHandler 处理登录与注册。
type AuthHandler struct {
	userRepo repository.UserRepository
	tokens   *auth.Tokens
}

// NewAuthHandler 创建 AuthHandler。
func NewAuthHandler(userRepo repository.UserRepository, tokens *auth.Tokens) *AuthHandler {
	return &AuthHandler{userRepo: userRepo, tokens: tokens}
}

// authResponse 是登录与注册的响应。user 与 GET /api/user/profile 的 data 是同一个形状：
// model.User 的 JSON（不含密码哈希，可为 NULL 的列是字符串或 null）
type authResponse struct {
	Token string     `json:"token"`
	User  model.User `json:"user"`
}

// RegisterRequest represents the registration request body
type RegisterRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Email    string `json:"email"`
	Phone    string `json:"phone"`
}

// LoginHandler handles user login requests. username 字段可以是用户名或邮箱。
func (h *AuthHandler) LoginHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if req.Username == "" || req.Password == "" {
		http.Error(w, "Username/Email and password are required", http.StatusBadRequest)
		return
	}

	user, err := h.loginUser(req.Username, req.Password)
	if err != nil {
		logger.Error("[Login] 查询用户失败", logger.ErrorField(err))
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	if user == nil {
		logger.Warn("[Login] 用户名或密码错误", logger.String("username", req.Username))
		http.Error(w, "Invalid username/email or password", http.StatusUnauthorized)
		return
	}

	token, err := h.tokens.Issue(user.ID, user.Username)
	if err != nil {
		logger.Error("[Login] 生成Token失败", logger.ErrorField(err))
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	logger.Info("[Login] 登录成功", logger.String("username", user.Username))
	writeJSON(w, http.StatusOK, authResponse{Token: token, User: *user})
}

// loginUser 按登录框里填的用户名或邮箱找到密码对得上的用户，都对不上时返回 nil。
// 带 @ 时先试邮箱、再试用户名：注册不限制用户名里的字符，也不查用户名是否等于别人的邮箱。
// 原来带 @ 的先按邮箱找，找到了就不再看用户名：用户名恰好是别人邮箱的用户，密码对也登录不了
func (h *AuthHandler) loginUser(name, password string) (*model.User, error) {
	lookups := []func(string) (*model.User, error){h.userRepo.GetUserByUsername}
	if strings.Contains(name, "@") {
		lookups = []func(string) (*model.User, error){h.userRepo.GetUserByEmail, h.userRepo.GetUserByUsername}
	}
	for _, lookup := range lookups {
		user, err := lookup(name)
		if err != nil {
			return nil, err
		}
		if user != nil && auth.VerifyPassword(password, user.PasswordHash) {
			return user, nil
		}
	}
	return nil, nil
}

// RegisterHandler handles user registration requests
func (h *AuthHandler) RegisterHandler(w http.ResponseWriter, r *http.Request) {
	var req RegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if req.Username == "" || req.Password == "" || req.Email == "" {
		http.Error(w, "Username, password and email are required", http.StatusBadRequest)
		return
	}
	if problem := tooLongField(
		userField{"username", req.Username, maxUsernameLength},
		userField{"email", req.Email, maxEmailLength},
		userField{"phone", req.Phone, maxPhoneLength},
	); problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}

	hashedPassword, err := auth.HashPassword(req.Password)
	if err != nil {
		http.Error(w, "Failed to process password", http.StatusInternalServerError)
		return
	}

	user := &model.User{
		Username:     req.Username,
		Email:        req.Email,
		PasswordHash: hashedPassword,
		Phone:        model.NewNullString(req.Phone),
	}

	userID, err := h.userRepo.CreateUser(user)
	if errors.Is(err, repository.ErrDuplicateUser) {
		logger.Warn("[Register] 用户名或邮箱已存在",
			logger.String("username", req.Username),
			logger.String("email", req.Email))
		http.Error(w, "Username or email already exists", http.StatusConflict)
		return
	}
	if err != nil {
		logger.Error("[Register] 创建用户失败", logger.ErrorField(err))
		http.Error(w, "Failed to create user", http.StatusInternalServerError)
		return
	}

	// 读回新用户：注册时间等列由数据库填写，响应里的用户与登录时的一样完整
	created, err := h.userRepo.GetUserByID(userID)
	if err == nil && created == nil {
		err = errors.New("created user not found")
	}
	if err != nil {
		logger.Error("[Register] 读取新用户失败", logger.Int64("userID", userID), logger.ErrorField(err))
		http.Error(w, "Failed to load created user", http.StatusInternalServerError)
		return
	}

	token, err := h.tokens.Issue(created.ID, created.Username)
	if err != nil {
		http.Error(w, "Failed to generate token", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, authResponse{Token: token, User: *created})
}
