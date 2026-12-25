package server

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/config"
	"Bt1QFM/core/agent"
	"Bt1QFM/core/audio"
	"Bt1QFM/core/auth"
	"Bt1QFM/core/netease"
	"Bt1QFM/core/room"
	"Bt1QFM/db"
	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/repository"
	"Bt1QFM/storage"

	"github.com/gorilla/mux"
)

// Start initializes and starts the HTTP server.
func Start() {
	cfg := config.Load()

	// 初始化日志系统
	logger.InitLogger(logger.Config{
		Level:      cfg.LogLevel,   // LOG_LEVEL，默认 info
		OutputPath: "logs/app.log", // 日志文件路径
		MaxSize:    100,            // 单个日志文件最大大小（MB）
		MaxBackups: 10,             // 保留的旧日志文件数量
		MaxAge:     30,             // 日志文件保留天数
		Compress:   true,           // 压缩旧日志文件
	})

	// 设置服务器超时
	server := &http.Server{
		Addr:         ":8080",
		ReadTimeout:  300 * time.Second,
		WriteTimeout: 300 * time.Second,
		IdleTimeout:  1200 * time.Second,
	}

	// 初始化 MinIO 客户端
	if err := storage.InitMinio(cfg); err != nil {
		logger.Fatal("初始化 MinIO 失败", logger.ErrorField(err))
	}

	// Connect to the database
	if err := db.ConnectDB(cfg); err != nil {
		logger.Fatal("连接数据库失败", logger.ErrorField(err))
	}
	defer db.DB.Close()

	// Connect to Redis
	if err := cache.ConnectRedis(cfg); err != nil {
		logger.Fatal("连接 Redis 失败", logger.ErrorField(err))
	}
	defer cache.CloseRedis()
	logger.Info("成功连接到 Redis")

	// Connect to GORM database (for new room module)
	if err := db.ConnectGormDB(cfg); err != nil {
		logger.Fatal("连接 GORM 数据库失败", logger.ErrorField(err))
	}
	defer db.CloseGormDB()
	logger.Info("成功连接到 GORM 数据库")

	if err := db.MigrateRoomTables(); err != nil {
		logger.Fatal("房间模型迁移失败", logger.ErrorField(err))
	}

	// Initialize database schema
	if err := db.InitDB(); err != nil {
		logger.Fatal("初始化数据库失败", logger.ErrorField(err))
	}

	// Create necessary directories if they don't exist
	ensureDirExists(cfg.StaticDir)
	ensureDirExists(cfg.UploadDir)      // Base upload directory
	ensureDirExists(cfg.AudioUploadDir) // For audio files
	ensureDirExists(cfg.CoverUploadDir) // For cover art

	// 进程里唯一的网易云客户端，注入给流处理器、接口、AI 助手与房间。
	// 流处理器用它解析歌曲下载地址；解析成功的歌曲在后台记录元数据（加入歌单时读取），不拖慢首个分片
	neteaseClient := netease.NewClient(cfg.NeteaseAPIURL, cfg.NeteaseCookie)
	streamProcessor := audio.NewStreamProcessor(cfg, func(ctx context.Context, songID string) (string, error) {
		songURL, err := neteaseClient.GetSongURL(ctx, songID)
		if err == nil {
			go func() {
				// 在后台记录，不随这次转码结束而取消
				if err := neteaseClient.RecordSong(context.Background(), songID, songURL); err != nil {
					logger.Warn("记录网易云歌曲元数据失败", logger.String("songId", songID), logger.ErrorField(err))
				}
			}()
		}
		return songURL, err
	})
	streamProcessor.RearmTempCleanup() // 重启丢了上次进程里到期清理的定时器
	trackRepo := repository.NewMySQLTrackRepository()
	userRepo := repository.NewMySQLUserRepository(db.DB)
	albumRepo := repository.NewMySQLAlbumRepository(db.DB)
	announcementRepo := repository.NewAnnouncementRepository()
	chatRepo := repository.NewMySQLChatRepository(db.DB)

	if err := bootstrapAdmin(cfg, userRepo); err != nil {
		logger.Fatal("创建初始账号失败", logger.ErrorField(err))
	}

	// 认证：唯一的 token 签发/校验实例，所有需要登录的路由都包 requireAuth
	tokens := auth.NewTokens(cfg.JWTSecret)
	requireAuth := authenticator{tokens: tokens}.Require

	// 初始化处理器
	apiHandler := NewAPIHandler(trackRepo, userRepo, albumRepo, streamProcessor, cfg)
	apiHandler.recoverInterruptedTracks() // 在接受请求之前：之后新上传的曲目也是 transcoding
	authHandler := NewAuthHandler(userRepo, tokens)
	neteaseHandler := newNeteaseHandler(neteaseClient)
	userHandler := NewUserHandler(userRepo)
	announcementHandler := NewAnnouncementHandler(announcementRepo)

	// 初始化聊天处理器
	agentConfig := &agent.MusicAgentConfig{
		APIBaseURL:  cfg.AgentAPIBaseURL,
		APIKey:      cfg.AgentAPIKey,
		Model:       cfg.AgentModel,
		MaxTokens:   cfg.AgentMaxTokens,
		Temperature: cfg.AgentTemperature,
	}

	logger.Info("Agent config initialized",
		logger.String("model", agentConfig.Model),
		logger.Int("maxTokens", agentConfig.MaxTokens),
		logger.Float64("temperature", agentConfig.Temperature),
		logger.String("apiBaseURL", agentConfig.APIBaseURL))

	chatHandler := NewChatHandler(chatRepo, agent.NewMusicAgent(agentConfig, neteaseClient.SearchSongCards))

	// 🏠 初始化房间系统
	logger.Info("初始化房间系统...")
	roomRepo := repository.NewGormRoomRepository(db.GormDB)
	roomCache := cache.NewRoomCache()
	roomHub := room.NewRoomHub()
	go roomHub.Run() // 启动 Hub 主循环
	roomManager := room.NewRoomManager(roomRepo, roomCache, roomHub, streamProcessor, neteaseClient)
	roomHandler := NewRoomHandler(roomManager, userRepo)
	logger.Info("房间系统初始化完成")

	router := newRouter()

	// 网易云音乐相关的API端点
	router.HandleFunc("/api/netease/search", neteaseHandler.search).Methods(http.MethodGet)
	router.HandleFunc("/api/netease/song/detail", neteaseHandler.songDetail).Methods(http.MethodGet)
	router.HandleFunc("/api/netease/song/details", neteaseHandler.songDetails).Methods(http.MethodGet)
	router.HandleFunc("/api/netease/song/dynamic/cover", neteaseHandler.dynamicCover).Methods(http.MethodGet)
	router.HandleFunc("/api/netease/lyric/new", neteaseHandler.lyric).Methods(http.MethodGet)
	// 网易云收藏：按 uid、昵称或歌单 id 查询，客户端以匿名身份请求
	router.HandleFunc("/api/netease/user/playlist", neteaseHandler.userPlaylists).Methods(http.MethodGet)
	router.HandleFunc("/api/netease/get/userids", neteaseHandler.userIDs).Methods(http.MethodGet)
	router.HandleFunc("/api/netease/playlist/detail", neteaseHandler.playlistDetail).Methods(http.MethodGet)

	// API Endpoints
	router.HandleFunc("/api/tracks", requireAuth(apiHandler.GetTracksHandler)).Methods(http.MethodGet)
	router.HandleFunc("/api/tracks/{id}", requireAuth(apiHandler.DeleteTrackHandler)).Methods(http.MethodDelete)
	router.HandleFunc("/api/upload", requireAuth(apiHandler.UploadTrackHandler)).Methods(http.MethodPost)
	router.HandleFunc("/api/upload/cover", requireAuth(apiHandler.UploadCoverHandler)).Methods(http.MethodPost)

	RegisterPlaylistRoutes(router, apiHandler, requireAuth)

	RegisterAlbumRoutes(router, apiHandler, requireAuth)

	// 用户认证相关的API端点
	router.HandleFunc("/api/auth/login", authHandler.LoginHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/auth/register", authHandler.RegisterHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/user/profile", requireAuth(userHandler.GetUserProfileHandler)).Methods(http.MethodGet)
	router.HandleFunc("/api/user/profile", requireAuth(userHandler.UpdateUserProfileHandler)).Methods(http.MethodPut)
	router.HandleFunc("/api/user/netease/update", requireAuth(userHandler.UpdateNeteaseInfoHandler)).Methods(http.MethodPost)

	// 🎉 公告相关的API端点 - 正式上线
	logger.Info("注册公告系统API端点...")
	RegisterAnnouncementRoutes(router, announcementHandler, requireAuth)
	logger.Info("公告系统API端点注册完成",
		logger.String("endpoints", "GET /api/announcements, GET /api/announcements/unread, PUT /api/announcements/{id}/read, POST /api/announcements, DELETE /api/announcements/{id}, GET /api/announcements/stats"))

	// 🤖 AI聊天助手相关的API端点
	logger.Info("注册AI聊天助手API端点...")
	router.HandleFunc("/api/chat/history", requireAuth(chatHandler.GetChatHistoryHandler)).Methods(http.MethodGet)
	router.HandleFunc("/api/chat/clear", requireAuth(chatHandler.ClearChatHistoryHandler)).Methods(http.MethodDelete)
	router.HandleFunc("/ws/chat", requireAuth(chatHandler.WebSocketChatHandler))
	logger.Info("AI聊天助手API端点注册完成",
		logger.String("endpoints", "GET /api/chat/history, DELETE /api/chat/clear, WS /ws/chat"))

	// 🏠 房间系统相关的API端点
	logger.Info("注册房间系统API端点...")
	RegisterRoomRoutes(router, roomHandler, requireAuth)

	// 🎵 流媒体服务路由
	streamHandler := NewStreamHandler(streamProcessor)
	router.PathPrefix(model.StreamURLPrefix).Handler(streamHandler)

	// 📦 MinIO 静态文件服务路由
	staticHandler := NewStaticHandler(cfg)
	router.PathPrefix("/static/").Handler(staticHandler)

	// Static file serving
	uploadsFileServer := http.FileServer(http.Dir(cfg.UploadDir))
	router.PathPrefix("/uploads/").Handler(http.StripPrefix("/uploads/", uploadsFileServer))

	addFallback(router) // 必须是最后一条路由

	server.Handler = router

	// 创建一个通道来接收操作系统信号
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

	// 在goroutine中启动服务器
	go func() {
		logger.Info("🚀 Bt1QFM 服务器启动中...",
			logger.String("port", "8080"),
			logger.String("api_base", "http://localhost:8080/api/"),
			logger.String("announcements_api", "http://localhost:8080/api/announcements"),
			logger.String("upload_url", "http://localhost:8080/api/upload"),
			logger.String("tracks_url", "http://localhost:8080/api/tracks"),
			logger.String("stream_prefix", model.StreamURLPrefix),
		)

		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Fatal("服务器启动失败", logger.ErrorField(err))
		}
	}()

	// 等待中断信号
	<-stop
	logger.Info("正在关闭服务器...")

	// 停止房间 Hub
	roomHub.Stop()
	logger.Info("房间系统已停止")

	// 创建一个5秒超时的上下文
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 优雅关闭服务器
	if err := server.Shutdown(ctx); err != nil {
		logger.Fatal("服务器强制关闭", logger.ErrorField(err))
	}

	logger.Info("服务器已停止")
}

// newRouter 建路由器并装上 CORS 中间件。gorilla/mux 只给匹配到的路由套中间件：
// 路由都注册完后要调用 addFallback，OPTIONS 预检才都能经过中间件
func newRouter() *mux.Router {
	router := mux.NewRouter()
	router.Use(cors)
	return router
}

// cors 允许任意源访问，OPTIONS 预检直接回 200
func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS, HEAD")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Range")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Range")
		w.Header().Set("Access-Control-Max-Age", "86400") // 24 hours

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// addFallback 注册最后一条路由：没有路由接的请求回 404。
// 它也是 OPTIONS 预检的落脚点：API 路由大多限定了方法，预检对不上方法，落到这里才经过 CORS 中间件拿到 200；
// 没有它，预检回 405、不带 CORS 头。
// 原来这里是指向 web/ui 源码目录的文件服务：生产镜像里没有这个目录（一律 404），本地开发时带目录列表暴露 src/、node_modules/
func addFallback(router *mux.Router) {
	router.PathPrefix("/").Handler(http.NotFoundHandler())
}

func ensureDirExists(path string) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		logger.Info("创建目录", logger.String("path", path))
		if err := os.MkdirAll(path, 0755); err != nil {
			logger.Fatal("创建目录失败",
				logger.String("path", path),
				logger.ErrorField(err))
		}
	} else if err != nil {
		logger.Fatal("检查目录失败",
			logger.String("path", path),
			logger.ErrorField(err))
	}
}
