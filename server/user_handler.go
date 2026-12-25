package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"Bt1QFM/logger"
	"Bt1QFM/repository"
)

// UserHandler 用户处理器
type UserHandler struct {
	userRepo repository.UserRepository
}

// NewUserHandler 创建用户处理器
func NewUserHandler(userRepo repository.UserRepository) *UserHandler {
	return &UserHandler{
		userRepo: userRepo,
	}
}

// GetUserProfileHandler 获取用户资料
func (h *UserHandler) GetUserProfileHandler(w http.ResponseWriter, r *http.Request) {
	// 从上下文中获取用户ID
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	// 从数据库获取用户信息
	user, err := h.userRepo.GetUserByID(userID)
	if err != nil {
		logger.Error("获取用户信息失败", logger.ErrorField(err))
		http.Error(w, "Failed to get user profile", http.StatusInternalServerError)
		return
	}

	if user == nil {
		http.Error(w, "User not found", http.StatusNotFound)
		return
	}

	// 与登录、注册返回的 user 同一个形状（见 authResponse）
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"data":    user,
	})
}

// UpdateNeteaseInfoHandler 更新网易云信息
func (h *UserHandler) UpdateNeteaseInfoHandler(w http.ResponseWriter, r *http.Request) {
	// 解析请求体
	var req struct {
		NeteaseUsername string `json:"neteaseUsername"`
		NeteaseUID      string `json:"neteaseUID"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if problem := tooLongField(
		userField{"neteaseUsername", req.NeteaseUsername, maxNeteaseUsernameLength},
		userField{"neteaseUID", req.NeteaseUID, maxNeteaseUIDLength},
	); problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}

	// 从上下文中获取用户ID
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	// 更新用户网易云信息
	if err := h.userRepo.UpdateNeteaseInfo(userID, req.NeteaseUsername, req.NeteaseUID); err != nil {
		logger.Error("更新用户网易云信息失败", logger.ErrorField(err))
		http.Error(w, "Failed to update netease info", http.StatusInternalServerError)
		return
	}

	// 返回成功响应
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"message": "Netease info updated successfully",
	})
}

// UpdateUserProfileHandler 更新用户资料
func (h *UserHandler) UpdateUserProfileHandler(w http.ResponseWriter, r *http.Request) {
	// 解析请求体
	var req struct {
		Username        string `json:"username"`
		Email           string `json:"email"`
		Phone           string `json:"phone"`
		NeteaseUsername string `json:"neteaseUsername"`
		NeteaseUID      string `json:"neteaseUID"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// 与注册一样，用户名与邮箱必填：原来空串照样写进库
	if req.Username == "" || req.Email == "" {
		http.Error(w, "Username and email are required", http.StatusBadRequest)
		return
	}
	if problem := tooLongField(
		userField{"username", req.Username, maxUsernameLength},
		userField{"email", req.Email, maxEmailLength},
		userField{"phone", req.Phone, maxPhoneLength},
		userField{"neteaseUsername", req.NeteaseUsername, maxNeteaseUsernameLength},
		userField{"neteaseUID", req.NeteaseUID, maxNeteaseUIDLength},
	); problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}

	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	// 只查改了的那一项：此前已经与别人撞上的老用户（见 identityTaken）只改手机号时不被挡住
	current, err := h.userRepo.GetUserByID(caller.UserID)
	if err != nil {
		logger.Error("查询用户失败", logger.Int64("userID", caller.UserID), logger.ErrorField(err))
		http.Error(w, "Failed to update user profile", http.StatusInternalServerError)
		return
	}
	if current == nil {
		http.Error(w, "User not found", http.StatusNotFound)
		return
	}
	newUsername, newEmail := req.Username, req.Email
	if newUsername == current.Username {
		newUsername = ""
	}
	if newEmail == current.Email {
		newEmail = ""
	}
	if problem := paddedField(userField{"username", newUsername, maxUsernameLength}, userField{"email", newEmail, maxEmailLength}); problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}
	taken, err := identityTaken(h.userRepo, caller.UserID, newUsername, newEmail)
	if err != nil {
		logger.Error("查询用户失败", logger.Int64("userID", caller.UserID), logger.ErrorField(err))
		http.Error(w, "Failed to update user profile", http.StatusInternalServerError)
		return
	}
	if taken {
		http.Error(w, "Username or email already exists", http.StatusConflict)
		return
	}
	err = h.userRepo.UpdateUserProfile(caller.UserID, repository.ProfileUpdate{
		Username:        req.Username,
		Email:           req.Email,
		Phone:           req.Phone,
		NeteaseUsername: req.NeteaseUsername,
		NeteaseUID:      req.NeteaseUID,
	})
	if errors.Is(err, repository.ErrDuplicateUser) {
		http.Error(w, "Username or email already exists", http.StatusConflict)
		return
	}
	if err != nil {
		logger.Error("更新用户资料失败", logger.Int64("userID", caller.UserID), logger.ErrorField(err))
		http.Error(w, "Failed to update user profile", http.StatusInternalServerError)
		return
	}

	// 返回成功响应
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"message": "Profile updated successfully",
	})
}
