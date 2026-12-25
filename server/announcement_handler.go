package server

import (
	"net/http"

	"Bt1QFM/core/auth"
	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/repository"

	"github.com/gorilla/mux"
)

// AnnouncementHandler 处理系统公告。读接口对所有登录用户开放，写接口只对管理员开放。
type AnnouncementHandler struct {
	announcementRepo *repository.AnnouncementRepository
}

func NewAnnouncementHandler(announcementRepo *repository.AnnouncementRepository) *AnnouncementHandler {
	return &AnnouncementHandler{announcementRepo: announcementRepo}
}

// validAnnouncementTypes 与前端 AnnouncementManageView 的类型选项一致。
var validAnnouncementTypes = map[string]bool{"info": true, "warning": true, "success": true, "error": true}

// announcementFail 输出公告接口的统一错误体 {"success":false,"message":...}。
func announcementFail(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]interface{}{"success": false, "message": message})
}

// announcementUser 返回当前用户；公告表的 user_id 列是无符号整数。
func announcementUser(w http.ResponseWriter, r *http.Request) (auth.Identity, uint, bool) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		announcementFail(w, http.StatusUnauthorized, "未授权访问")
		return auth.Identity{}, 0, false
	}
	return id, uint(id.UserID), true
}

func requireAdmin(w http.ResponseWriter, r *http.Request) (uint, bool) {
	id, uid, ok := announcementUser(w, r)
	if !ok {
		return 0, false
	}
	if !id.IsAdmin() {
		logger.Warn("公告管理操作被拒绝：非管理员", logger.Int64("userId", id.UserID))
		announcementFail(w, http.StatusForbidden, "需要管理员权限")
		return 0, false
	}
	return uid, true
}

// decodeAnnouncementRequest 解析并校验创建/更新请求。
func decodeAnnouncementRequest(w http.ResponseWriter, r *http.Request) (model.CreateAnnouncementRequest, bool) {
	var req model.CreateAnnouncementRequest
	// 公告接口的错误都是 JSON（前端 api/announcement.ts 读其中的 message），不用回纯文本的 decodeJSON
	if status, ok := readJSON(w, r, &req, maxJSONBody); !ok {
		message := "请求参数错误"
		if status == http.StatusRequestEntityTooLarge {
			message = "公告内容太长"
		}
		announcementFail(w, status, message)
		return req, false
	}
	if req.Title == "" || req.Content == "" || req.Version == "" || req.Type == "" {
		announcementFail(w, http.StatusBadRequest, "必填字段不能为空")
		return req, false
	}
	if !validAnnouncementTypes[req.Type] {
		announcementFail(w, http.StatusBadRequest, "公告类型无效")
		return req, false
	}
	return req, true
}

// existingAnnouncement 取路由里的公告 ID 并确认公告存在。
// 查询出错是 500 并记日志：原来一律回 404“公告不存在”，数据库故障时标记已读、更新、删除都像是公告没了，日志里也没有痕迹
func (h *AnnouncementHandler) existingAnnouncement(w http.ResponseWriter, r *http.Request) (*model.Announcement, bool) {
	announcementID := mux.Vars(r)["id"]
	if announcementID == "" {
		announcementFail(w, http.StatusBadRequest, "公告ID不能为空")
		return nil, false
	}
	announcement, err := h.announcementRepo.GetAnnouncementByID(announcementID)
	if err != nil {
		logger.Error("获取公告失败", logger.String("announcementId", announcementID), logger.ErrorField(err))
		announcementFail(w, http.StatusInternalServerError, "获取公告失败")
		return nil, false
	}
	if announcement == nil {
		announcementFail(w, http.StatusNotFound, "公告不存在")
		return nil, false
	}
	return announcement, true
}

// GetAnnouncements 获取公告列表（含当前用户的已读状态）
func (h *AnnouncementHandler) GetAnnouncements(w http.ResponseWriter, r *http.Request) {
	_, uid, ok := announcementUser(w, r)
	if !ok {
		return
	}
	announcements, err := h.announcementRepo.GetAnnouncementsWithReadStatus(uid)
	if err != nil {
		logger.Error("获取公告列表失败", logger.Any("userId", uid), logger.ErrorField(err))
		announcementFail(w, http.StatusInternalServerError, "获取公告失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "data": announcements})
}

// GetUnreadAnnouncements 获取未读公告
func (h *AnnouncementHandler) GetUnreadAnnouncements(w http.ResponseWriter, r *http.Request) {
	_, uid, ok := announcementUser(w, r)
	if !ok {
		return
	}
	announcements, err := h.announcementRepo.GetUnreadAnnouncements(uid)
	if err != nil {
		logger.Error("获取未读公告失败", logger.Any("userId", uid), logger.ErrorField(err))
		announcementFail(w, http.StatusInternalServerError, "获取未读公告失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "data": announcements})
}

// MarkAsRead 标记公告为已读
func (h *AnnouncementHandler) MarkAsRead(w http.ResponseWriter, r *http.Request) {
	_, uid, ok := announcementUser(w, r)
	if !ok {
		return
	}
	announcement, ok := h.existingAnnouncement(w, r)
	if !ok {
		return
	}
	if err := h.announcementRepo.MarkAsRead(uid, announcement.ID); err != nil {
		logger.Error("标记公告已读失败", logger.Any("userId", uid), logger.String("announcementId", announcement.ID), logger.ErrorField(err))
		announcementFail(w, http.StatusInternalServerError, "标记已读失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "message": "标记已读成功"})
}

// CreateAnnouncement 创建公告（管理员）
func (h *AnnouncementHandler) CreateAnnouncement(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	req, ok := decodeAnnouncementRequest(w, r)
	if !ok {
		return
	}

	announcement := model.NewAnnouncement(req, uid)
	if err := h.announcementRepo.CreateAnnouncement(announcement); err != nil {
		logger.Error("创建公告失败", logger.String("announcementId", announcement.ID), logger.ErrorField(err))
		announcementFail(w, http.StatusInternalServerError, "创建公告失败")
		return
	}

	logger.Info("创建公告", logger.String("announcementId", announcement.ID), logger.String("title", announcement.Title))
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"data":    announcement.ToResponse(false),
		"message": "创建公告成功",
	})
}

// UpdateAnnouncement 更新公告（管理员）
func (h *AnnouncementHandler) UpdateAnnouncement(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	req, ok := decodeAnnouncementRequest(w, r)
	if !ok {
		return
	}
	announcement, ok := h.existingAnnouncement(w, r)
	if !ok {
		return
	}

	if err := h.announcementRepo.UpdateAnnouncement(announcement.ID, req); err != nil {
		logger.Error("更新公告失败", logger.String("announcementId", announcement.ID), logger.ErrorField(err))
		announcementFail(w, http.StatusInternalServerError, "更新公告失败")
		return
	}
	updated, err := h.announcementRepo.GetAnnouncementByID(announcement.ID)
	if err != nil {
		logger.Error("获取更新后的公告失败", logger.String("announcementId", announcement.ID), logger.ErrorField(err))
		announcementFail(w, http.StatusInternalServerError, "获取更新后的公告失败")
		return
	}
	if updated == nil { // 更新之后、重新读出之前被删掉了
		announcementFail(w, http.StatusNotFound, "公告不存在")
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"data":    updated.ToResponse(false),
		"message": "更新公告成功",
	})
}

// DeleteAnnouncement 软删除公告（管理员）
func (h *AnnouncementHandler) DeleteAnnouncement(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	announcement, ok := h.existingAnnouncement(w, r)
	if !ok {
		return
	}
	if err := h.announcementRepo.DeleteAnnouncement(announcement.ID); err != nil {
		logger.Error("删除公告失败", logger.String("announcementId", announcement.ID), logger.ErrorField(err))
		announcementFail(w, http.StatusInternalServerError, "删除公告失败")
		return
	}
	logger.Info("删除公告", logger.String("announcementId", announcement.ID), logger.String("title", announcement.Title))
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "message": "删除公告成功"})
}

// GetAnnouncementStats 获取公告统计信息（管理员）
func (h *AnnouncementHandler) GetAnnouncementStats(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	stats, err := h.announcementRepo.GetAnnouncementStats()
	if err != nil {
		logger.Error("获取公告统计失败", logger.ErrorField(err))
		announcementFail(w, http.StatusInternalServerError, "获取统计信息失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "data": stats})
}

// RegisterAnnouncementRoutes 注册公告相关路由
func RegisterAnnouncementRoutes(router *mux.Router, handler *AnnouncementHandler, requireAuth func(http.HandlerFunc) http.HandlerFunc) {
	router.HandleFunc("/api/announcements", requireAuth(handler.GetAnnouncements)).Methods(http.MethodGet)
	router.HandleFunc("/api/announcements/unread", requireAuth(handler.GetUnreadAnnouncements)).Methods(http.MethodGet)
	router.HandleFunc("/api/announcements/{id}/read", requireAuth(handler.MarkAsRead)).Methods(http.MethodPut)
	router.HandleFunc("/api/announcements", requireAuth(handler.CreateAnnouncement)).Methods(http.MethodPost)
	router.HandleFunc("/api/announcements/{id}", requireAuth(handler.UpdateAnnouncement)).Methods(http.MethodPut)
	router.HandleFunc("/api/announcements/{id}", requireAuth(handler.DeleteAnnouncement)).Methods(http.MethodDelete)
	router.HandleFunc("/api/announcements/stats", requireAuth(handler.GetAnnouncementStats)).Methods(http.MethodGet)
}
