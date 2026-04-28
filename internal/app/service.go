package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"VPN_server/internal/config"
	"VPN_server/internal/geodata"
	"VPN_server/internal/telegram"
	"VPN_server/internal/xray"

	"github.com/gin-gonic/gin"
	"github.com/skip2/go-qrcode"
)

type Service struct {
	cfgPath   string
	manager   *xray.Manager
	telegram  *telegram.Client
	httpSrv   *http.Server
	rotatorWg sync.WaitGroup
	statsWg   sync.WaitGroup
	botWg     sync.WaitGroup
	healthWg  sync.WaitGroup
	geoWg     sync.WaitGroup
	geodata   *geodata.Manager
}

type chatAccess struct {
	isAdmin bool
	user    *config.User
	chatID  string
}

func New(configPath string, cfg *config.Config) (*Service, error) {
	manager := xray.NewManager(configPath, cfg.Clone())
	tg := telegram.New(telegram.Config{
		BotToken:        cfg.Telegram.BotToken,
		ChatID:          cfg.Telegram.ChatID,
		AdminChatIDs:    cfg.Telegram.AdminChatIDs,
		Enabled:         cfg.Telegram.Enabled,
		PollIntervalSec: cfg.Telegram.PollIntervalSec,
	})

	service := &Service{
		cfgPath:  configPath,
		manager:  manager,
		telegram: tg,
		geodata: geodata.New(geodata.Config{
			Enabled:     cfg.Geodata.Enabled,
			AssetDir:    cfg.Geodata.AssetDir,
			UpdateHours: cfg.Geodata.UpdateHours,
			GeoIPURL:    cfg.Geodata.GeoIPURL,
			GeositeURL:  cfg.Geodata.GeositeURL,
		}),
	}
	service.httpSrv = &http.Server{
		Addr:         cfg.API.ListenAddress,
		Handler:      service.router(cfg.API.AuthToken),
		ReadTimeout:  time.Duration(cfg.API.ReadTimeoutSec) * time.Second,
		WriteTimeout: time.Duration(cfg.API.WriteTimeoutSec) * time.Second,
		IdleTimeout:  time.Duration(cfg.API.IdleTimeoutSec) * time.Second,
	}
	return service, nil
}

func (s *Service) Start(ctx context.Context) error {
	if _, err := s.geodata.Ensure(ctx); err != nil {
		return err
	}
	if err := s.manager.Start(ctx); err != nil {
		return err
	}

	cfg := s.manager.Snapshot()
	if cfg.Rotation.Enabled {
		s.rotatorWg.Add(1)
		go s.rotationLoop(ctx)
	}
	s.statsWg.Add(1)
	go s.statsLoop(ctx)
	if cfg.HealthCheck.Enabled {
		s.healthWg.Add(1)
		go s.healthLoop(ctx)
	}
	if cfg.Geodata.Enabled {
		s.geoWg.Add(1)
		go s.geodataLoop(ctx)
	}

	if s.telegram.Enabled() {
		s.botWg.Add(1)
		go s.telegramLoop(ctx)
	}
	if cfg.Rotation.NotifyOnBoot {
		if err := s.sendClientConfigs(context.Background(), "Server started"); err != nil {
			log.Printf("telegram notify on boot: %v", err)
		}
	}

	go func() {
		if err := s.httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("http server stopped: %v", err)
		}
	}()

	return nil
}

func (s *Service) Stop(ctx context.Context) error {
	httpErr := s.httpSrv.Shutdown(ctx)
	s.rotatorWg.Wait()
	s.statsWg.Wait()
	s.botWg.Wait()
	s.healthWg.Wait()
	s.geoWg.Wait()
	xrayErr := s.manager.Stop()

	if httpErr != nil {
		return httpErr
	}
	return xrayErr
}

func (s *Service) router(token string) http.Handler {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery())

	router.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	auth := router.Group("/")
	auth.Use(authMiddleware(token))

	auth.GET("/users", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"users": s.manager.ListUsers(),
		})
	})

	auth.POST("/users", func(c *gin.Context) {
		var req config.User
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if req.Email == "" || req.UUID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "email and uuid are required"})
			return
		}
		if err := s.manager.AddUser(c.Request.Context(), req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusCreated, gin.H{"status": "created"})
	})

	auth.DELETE("/users/:email", func(c *gin.Context) {
		if err := s.manager.DeleteUser(c.Request.Context(), c.Param("email")); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "deleted"})
	})

	auth.POST("/rotate", func(c *gin.Context) {
		result, err := s.manager.Rotate(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if err := s.sendClientConfigs(c.Request.Context(), "Manual rotation completed"); err != nil {
			log.Printf("telegram notify after manual rotation: %v", err)
		}
		c.JSON(http.StatusOK, result)
	})

	auth.POST("/rotate/short-id", func(c *gin.Context) {
		result, err := s.manager.RotateShortID(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, result)
	})

	auth.POST("/server-name", func(c *gin.Context) {
		var req struct {
			ServerName string `json:"server_name"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.ServerName == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "server_name is required"})
			return
		}
		result, err := s.manager.UpdateServerName(c.Request.Context(), req.ServerName)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, result)
	})

	auth.GET("/client-configs", func(c *gin.Context) {
		configs, err := s.manager.RenderClientConfigs()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"configs": configs})
	})

	auth.GET("/share-links", func(c *gin.Context) {
		links, err := s.manager.ShareLinks()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"links": links})
	})

	auth.GET("/stats", func(c *gin.Context) {
		snapshot, err := s.manager.CollectStats(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, snapshot)
	})

	auth.GET("/server", func(c *gin.Context) {
		cfg := s.manager.Snapshot()
		publicKey, err := config.PublicKeyFromPrivateKey(cfg.Server.Reality.PrivateKey)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"domain":       cfg.Server.Domain,
			"listen_port":  cfg.Server.ListenPort,
			"public_key":   publicKey,
			"short_ids":    cfg.Server.Reality.ShortIDs,
			"inbound_tag":  cfg.Server.InboundTag,
			"server_names": cfg.Server.Reality.ServerNames,
		})
	})

	return router
}

func authMiddleware(token string) gin.HandlerFunc {
	expected := "Bearer " + token
	return func(c *gin.Context) {
		if c.GetHeader("Authorization") != expected {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.Next()
	}
}

func (s *Service) rotationLoop(ctx context.Context) {
	defer s.rotatorWg.Done()
	for {
		waitFor := untilNextRotation(time.Now(), s.manager.Snapshot().Rotation.At)
		timer := time.NewTimer(waitFor)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			if _, err := s.manager.Rotate(context.Background()); err != nil {
				log.Printf("rotation error: %v", err)
				continue
			}
			if err := s.sendClientConfigs(context.Background(), "Automatic rotation completed"); err != nil {
				log.Printf("telegram notify after rotation: %v", err)
			}
		}
	}
}

func (s *Service) statsLoop(ctx context.Context) {
	defer s.statsWg.Done()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := s.manager.CollectStats(context.Background()); err != nil {
				log.Printf("stats poll error: %v", err)
			}
		}
	}
}

func (s *Service) healthLoop(ctx context.Context) {
	defer s.healthWg.Done()

	cfg := s.manager.Snapshot()
	ticker := time.NewTicker(time.Duration(cfg.HealthCheck.IntervalMinutes) * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			probeCtx, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.HealthCheck.TimeoutSec)*time.Second)
			err := s.manager.ProbeURL(probeCtx, cfg.HealthCheck.ProbeURL)
			cancel()
			if err == nil {
				continue
			}

			log.Printf("health check failed: %v", err)
			if !cfg.HealthCheck.RestartOnFailure {
				continue
			}
			restartCtx, restartCancel := context.WithTimeout(context.Background(), 30*time.Second)
			restartErr := s.manager.Restart(restartCtx)
			restartCancel()
			if restartErr != nil {
				log.Printf("xray restart after health failure failed: %v", restartErr)
				continue
			}
			log.Printf("xray instance restarted after failed probe")
		}
	}
}

func (s *Service) geodataLoop(ctx context.Context) {
	defer s.geoWg.Done()

	ticker := time.NewTicker(s.geodata.UpdateInterval())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			updated, err := s.geodata.Ensure(context.Background())
			if err != nil {
				log.Printf("geodata update failed: %v", err)
				continue
			}
			if !updated {
				continue
			}

			restartCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err = s.manager.Restart(restartCtx)
			cancel()
			if err != nil {
				log.Printf("xray restart after geodata update failed: %v", err)
				continue
			}
			log.Printf("xray instance restarted after geodata update")
		}
	}
}

func (s *Service) telegramLoop(ctx context.Context) {
	defer s.botWg.Done()

	var offset int64
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		updates, err := s.telegram.GetUpdates(ctx, offset)
		if err != nil {
			log.Printf("telegram polling error: %v", err)
			time.Sleep(s.telegram.PollInterval())
			continue
		}

		for _, update := range updates {
			offset = update.UpdateID + 1
			if update.Message == nil || update.Message.Text == "" {
				continue
			}
			access := s.resolveChatAccess(telegram.ChatIDString(update.Message.Chat.ID))
			if access == nil {
				log.Printf("telegram command ignored from unauthorized chat %d", update.Message.Chat.ID)
				continue
			}
			if err := s.handleTelegramCommand(ctx, access, update.Message.Text); err != nil {
				log.Printf("telegram command error: %v", err)
				_ = s.telegram.SendMessageToChat(context.Background(), access.chatID, "Command failed: "+err.Error())
			}
		}

		if len(updates) == 0 {
			time.Sleep(s.telegram.PollInterval())
		}
	}
}

func (s *Service) handleTelegramCommand(ctx context.Context, access *chatAccess, text string) error {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return nil
	}

	switch fields[0] {
	case "/help", "/start":
		commands := []string{
			"Available commands:",
			"/links - send VLESS share links",
			"/qr [email] - send QR code for one user or the first user",
			"/server - show current server params",
		}
		if access.isAdmin {
			commands = append(commands,
				"/stats - send traffic summary and graph",
				"/health - run probe through Xray",
				"/rotate_shortid - rotate short_id",
				"/set_server_name <name> - change active server_name",
			)
		}
		return s.telegram.SendMessageToChat(ctx, access.chatID, strings.Join(commands, "\n"))
	case "/links":
		return s.sendClientConfigsToChat(ctx, access.chatID, "Current share links", access)
	case "/qr":
		email := ""
		if len(fields) > 1 {
			email = fields[1]
		}
		return s.sendQRCode(ctx, access.chatID, access, email)
	case "/stats":
		if !access.isAdmin {
			return s.telegram.SendMessageToChat(ctx, access.chatID, "This command is only available for admins")
		}
		snapshot, err := s.manager.CollectStats(ctx)
		if err != nil {
			return err
		}
		return s.telegram.SendMessageToChat(ctx, access.chatID, formatStatsMessage(snapshot))
	case "/health":
		if !access.isAdmin {
			return s.telegram.SendMessageToChat(ctx, access.chatID, "This command is only available for admins")
		}
		cfg := s.manager.Snapshot()
		probeCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.HealthCheck.TimeoutSec)*time.Second)
		err := s.manager.ProbeURL(probeCtx, cfg.HealthCheck.ProbeURL)
		cancel()
		if err != nil {
			return s.telegram.SendMessageToChat(ctx, access.chatID, "Health probe failed: "+err.Error())
		}
		return s.telegram.SendMessageToChat(ctx, access.chatID, "Health probe OK: "+cfg.HealthCheck.ProbeURL)
	case "/rotate_shortid":
		if !access.isAdmin {
			return s.telegram.SendMessageToChat(ctx, access.chatID, "This command is only available for admins")
		}
		result, err := s.manager.RotateShortID(ctx)
		if err != nil {
			return err
		}
		if err := s.telegram.SendMessageToChat(ctx, access.chatID, fmt.Sprintf("short_id rotated\nserver_name: %s\nshort_id: %s\npublic_key: %s", result.ServerName, result.ShortID, result.PublicKey)); err != nil {
			return err
		}
		return s.sendClientConfigs(ctx, "Updated share links after short_id rotation")
	case "/set_server_name":
		if !access.isAdmin {
			return s.telegram.SendMessageToChat(ctx, access.chatID, "This command is only available for admins")
		}
		if len(fields) < 2 {
			return fmt.Errorf("usage: /set_server_name <name>")
		}
		serverName := fields[1]
		result, err := s.manager.UpdateServerName(ctx, serverName)
		if err != nil {
			return err
		}
		if err := s.telegram.SendMessageToChat(ctx, access.chatID, fmt.Sprintf("server_name updated to %s\nshort_id: %s\npublic_key: %s", result.ServerName, result.ShortID, result.PublicKey)); err != nil {
			return err
		}
		return s.sendClientConfigs(ctx, "Updated share links after server_name change")
	case "/server":
		cfg := s.manager.Snapshot()
		publicKey, err := config.PublicKeyFromPrivateKey(cfg.Server.Reality.PrivateKey)
		if err != nil {
			return err
		}
		return s.telegram.SendMessageToChat(ctx, access.chatID, fmt.Sprintf(
			"domain: %s\nport: %d\nserver_name: %s\nshort_id: %s\npublic_key: %s",
			cfg.Server.Domain,
			cfg.Server.ListenPort,
			firstOrEmpty(cfg.Server.Reality.ServerNames),
			firstOrEmpty(cfg.Server.Reality.ShortIDs),
			publicKey,
		))
	default:
		return s.telegram.SendMessageToChat(ctx, access.chatID, "Unknown command. Use /help")
	}
}

func untilNextRotation(now time.Time, hhmm string) time.Duration {
	target, err := time.ParseInLocation("15:04", hhmm, now.Location())
	if err != nil {
		return 24 * time.Hour
	}
	next := time.Date(now.Year(), now.Month(), now.Day(), target.Hour(), target.Minute(), 0, 0, now.Location())
	if !next.After(now) {
		next = next.Add(24 * time.Hour)
	}
	return next.Sub(now)
}

func (s *Service) sendClientConfigs(ctx context.Context, header string) error {
	adminIDs := s.telegram.AdminChatIDs()
	for _, chatID := range adminIDs {
		if err := s.sendClientConfigsToChat(ctx, chatID, header, &chatAccess{isAdmin: true, chatID: chatID}); err != nil {
			return err
		}
	}

	for _, user := range s.manager.ListUsers() {
		if user.TelegramChatID == "" {
			continue
		}
		userCopy := user
		if err := s.sendClientConfigsToChat(ctx, user.TelegramChatID, header, &chatAccess{chatID: user.TelegramChatID, user: &userCopy}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) sendClientConfigsToChat(ctx context.Context, chatID string, header string, access *chatAccess) error {
	cfg := s.manager.Snapshot()
	links, err := s.manager.ShareLinks()
	if err != nil {
		return err
	}

	publicKey, err := config.PublicKeyFromPrivateKey(cfg.Server.Reality.PrivateKey)
	if err != nil {
		return err
	}

	var message strings.Builder
	message.WriteString(header)
	message.WriteString("\n")
	message.WriteString(fmt.Sprintf("Domain: %s\n", cfg.Server.Domain))
	message.WriteString(fmt.Sprintf("Port: %d\n", cfg.Server.ListenPort))
	message.WriteString(fmt.Sprintf("Server name: %s\n", firstOrEmpty(cfg.Server.Reality.ServerNames)))
	message.WriteString(fmt.Sprintf("Public key: %s\n", publicKey))
	if len(cfg.Server.Reality.ShortIDs) > 0 {
		message.WriteString(fmt.Sprintf("Short ID: %s\n", cfg.Server.Reality.ShortIDs[0]))
	}
	message.WriteString("\n")

	if access != nil && !access.isAdmin && access.user != nil {
		for _, item := range links {
			if item.Email != access.user.Email {
				continue
			}
			message.WriteString(item.Email)
			message.WriteString(": ")
			message.WriteString(item.Link)
			message.WriteString("\n\n")
			return s.telegram.SendMessageToChat(ctx, chatID, strings.TrimSpace(message.String()))
		}
		return s.telegram.SendMessageToChat(ctx, chatID, "No share link found for your account")
	}

	for _, item := range links {
		message.WriteString(item.Email)
		message.WriteString(": ")
		message.WriteString(item.Link)
		message.WriteString("\n\n")
	}

	return s.telegram.SendMessageToChat(ctx, chatID, strings.TrimSpace(message.String()))
}

func (s *Service) sendQRCode(ctx context.Context, chatID string, access *chatAccess, email string) error {
	links, err := s.manager.ShareLinks()
	if err != nil {
		return err
	}
	if len(links) == 0 {
		return fmt.Errorf("no users configured")
	}

	selected := links[0]
	if access != nil && !access.isAdmin && access.user != nil {
		email = access.user.Email
	}
	if email != "" {
		found := false
		for _, link := range links {
			if link.Email == email {
				selected = link
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("user %s not found", email)
		}
	}

	png, err := qrcode.Encode(selected.Link, qrcode.Medium, 512)
	if err != nil {
		return fmt.Errorf("generate qr png: %w", err)
	}
	return s.telegram.SendPhotoToChat(ctx, chatID, selected.Email+".png", png, "QR for "+selected.Email)
}

func formatStatsMessage(snapshot *xray.StatsSnapshot) string {
	var b strings.Builder
	b.WriteString("Traffic stats\n")
	b.WriteString(fmt.Sprintf("Collected: %s\n", snapshot.CollectedAt.Format(time.RFC3339)))
	b.WriteString(fmt.Sprintf("Total: %s\n", humanBytes(snapshot.TotalTraffic)))
	b.WriteString(fmt.Sprintf("Online: %d\n\n", len(snapshot.OnlineUsers)))
	if snapshot.Graph != "" {
		b.WriteString(snapshot.Graph)
		b.WriteString("\n\n")
	}
	for _, user := range snapshot.Users {
		status := "offline"
		if user.Online {
			status = "online"
		}
		b.WriteString(fmt.Sprintf(
			"%s: up %s, down %s, total %s, last sample %s, %s\n",
			user.Email,
			humanBytes(user.Uplink),
			humanBytes(user.Downlink),
			humanBytes(user.Total),
			humanBytes(user.SampleDelta),
			status,
		))
	}
	return strings.TrimSpace(b.String())
}

func firstOrEmpty(items []string) string {
	if len(items) == 0 {
		return ""
	}
	return items[0]
}

func (s *Service) resolveChatAccess(chatID string) *chatAccess {
	for _, adminID := range s.telegram.AdminChatIDs() {
		if adminID == chatID {
			return &chatAccess{isAdmin: true, chatID: chatID}
		}
	}
	for _, user := range s.manager.ListUsers() {
		if user.TelegramChatID == chatID {
			userCopy := user
			return &chatAccess{chatID: chatID, user: &userCopy}
		}
	}
	return nil
}

func humanBytes(value int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	size := float64(value)
	unit := 0
	for size >= 1024 && unit < len(units)-1 {
		size /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f%s", size, units[unit])
}
