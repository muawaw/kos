package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/muawaw/kos/internal/db"
	"github.com/muawaw/kos/internal/gateway"
	"github.com/muawaw/kos/internal/handlers"
	"github.com/muawaw/kos/internal/notify"
	"github.com/muawaw/kos/internal/storage"
	"github.com/muawaw/kos/internal/vault"
)

func main() {
	initAdmin := flag.Bool("init-admin", false, "Initialize super_admin user and data/tenants.json")
	seedRooms := flag.Bool("seed-rooms", false, "Also seed demo rooms when running --init-admin")
	adminUser := flag.String("admin-user", "owner", "Initial admin username for --init-admin")
	adminPass := flag.String("admin-pass", "", "Initial admin password for --init-admin (min 8 chars)")
	picUser := flag.String("pic-user", "", "Optional second admin (PIC) username for --init-admin")
	picPass := flag.String("pic-pass", "", "Optional second admin (PIC) password for --init-admin")
	flag.Parse()

	loadDotEnv(".env")

	dataDir := envOr("DATA_DIR", "data")
	hmacSecret := os.Getenv("APP_HMAC_SECRET")
	if hmacSecret == "" && !*initAdmin {
		log.Fatal("APP_HMAC_SECRET is required in .env or environment")
	}

	store, err := db.Open(filepath.Join(dataDir, "kosan.db"))
	if err != nil {
		log.Fatalf("open sqlite: %v", err)
	}
	defer store.Close()

	v := vault.NewStore(dataDir, hmacSecret)

	if *initAdmin {
		if err := runInitAdmin(store, v, *adminUser, *adminPass, *picUser, *picPass, *seedRooms); err != nil {
			log.Fatalf("init-admin failed: %v", err)
		}
		fmt.Println("Inisialisasi selesai: super_admin dan data/tenants.json siap digunakan.")
		return
	}

	if err := migrateLegacyAdmins(store, v); err != nil {
		log.Printf("warning: migrate legacy admins.json: %v", err)
	}

	isProd := strings.EqualFold(os.Getenv("PAYMENT_IS_PRODUCTION"), "true")
	gw, err := gateway.New(gateway.Config{
		Provider:           envOr("PAYMENT_PROVIDER", "midtrans"),
		IsProduction:       isProd,
		MidtransServerKey:  os.Getenv("MIDTRANS_SERVER_KEY"),
		XenditSecretKey:    os.Getenv("XENDIT_SECRET_KEY"),
		XenditWebhookToken: os.Getenv("XENDIT_WEBHOOK_TOKEN"),
		WebhookCallbackURL: buildWebhookURL(os.Getenv("APP_DOMAIN")),
	})
	if err != nil {
		log.Printf("warning: %v (QRIS generation will return 503 until configured)", err)
	}

	mediaStore := storage.NewMediaStore(dataDir)
	stopCleanup := startRetentionCleaner(store, mediaStore)
	defer stopCleanup()

	notifier := notify.NewFonnteClient(os.Getenv("FONNTE_TOKEN"))
	stopDueReminder := startDueReminderScheduler(store, v, notifier, os.Getenv("APP_DOMAIN"))
	defer stopDueReminder()

	addr := envOr("APP_ADDR", ":8080")
	srv, err := handlers.New(handlers.Config{
		DB:       store,
		Vault:    v,
		Gateway:  gw,
		Media:    mediaStore,
		Notifier: notifier,
		Bank: handlers.BankInfo{
			BankName:      envOr("BANK_NAME", "BCA"),
			AccountNumber: envOr("BANK_ACCOUNT_NUMBER", "Belum diatur di .env"),
			AccountHolder: envOr("BANK_ACCOUNT_HOLDER", "Pemilik Kos"),
		},
		SessionKey:          hmacSecret,
		Domain:              os.Getenv("APP_DOMAIN"),
		ListenAddr:          addr,
		SecureCookie:        strings.EqualFold(os.Getenv("APP_ENV"), "production"),
		PaymentIsProduction: isProd,
	})
	if err != nil {
		log.Fatalf("init handlers: %v", err)
	}

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		if lanIP := detectLANIPv4(); lanIP != "" && strings.HasPrefix(addr, ":") {
			log.Printf("kosan listening on %s (PC: http://localhost%s | HP Wi-Fi: http://%s%s)", addr, addr, lanIP, addr)
		} else {
			log.Printf("kosan listening on %s", addr)
		}
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
}

func runInitAdmin(store *db.Store, v *vault.Store, user1, pass1, user2, pass2 string, withDemoRooms bool) error {
	if pass1 == "" {
		return errors.New("provide --admin-pass (minimum 8 characters)")
	}
	hash1, err := vault.HashPassword(pass1)
	if err != nil {
		return err
	}
	if err := store.UpsertUser(user1, hash1, db.RoleSuperAdmin, db.AllPermissions); err != nil {
		return err
	}
	admins := []vault.AdminUser{{Username: user1, PasswordHash: hash1}}

	if user2 != "" {
		if pass2 == "" {
			return errors.New("provide --pic-pass when --pic-user is set")
		}
		hash2, err := vault.HashPassword(pass2)
		if err != nil {
			return err
		}
		if err := store.UpsertUser(user2, hash2, "pic", []string{db.PermDashboardView, db.PermRoomManage}); err != nil {
			return err
		}
		admins = append(admins, vault.AdminUser{Username: user2, PasswordHash: hash2})
	}
	if err := v.SaveAdmins(admins); err != nil {
		return err
	}

	if withDemoRooms {
		seed := defaultRooms()
		if err := store.SeedRooms(seed); err != nil {
			return err
		}
	}
	return v.EnsureTenantsFile(nil)
}

// migrateLegacyAdmins imports existing data/admins.json accounts into SQLite users once.
func migrateLegacyAdmins(store *db.Store, v *vault.Store) error {
	count, err := store.CountUsers()
	if err != nil || count > 0 {
		return err
	}
	legacy, err := v.ListAdmins()
	if err != nil || len(legacy) == 0 {
		return err
	}
	for i, a := range legacy {
		role := "pic"
		perms := []string{db.PermDashboardView, db.PermRoomManage}
		if i == 0 {
			role = db.RoleSuperAdmin
			perms = db.AllPermissions
		}
		if err := store.UpsertUser(a.Username, a.PasswordHash, role, perms); err != nil {
			return err
		}
	}
	log.Printf("migrated %d admin account(s) from admins.json into SQLite users table", len(legacy))
	return nil
}

func defaultRooms() []db.Room {
	rooms := make([]db.Room, 0, 24)
	for floor := 1; floor <= 2; floor++ {
		for num := 1; num <= 8; num++ {
			rooms = append(rooms, db.Room{
				PlaceSlug:    "tempat-1",
				RoomNumber:   fmt.Sprintf("%d%02d", floor, num),
				Floor:        floor,
				MonthlyPrice: 1500000,
				IsOccupied:   false,
				DueDay:       5,
			})
		}
	}
	for num := 1; num <= 8; num++ {
		rooms = append(rooms, db.Room{
			PlaceSlug:    "tempat-2",
			RoomNumber:   fmt.Sprintf("1%02d", num),
			Floor:        1,
			MonthlyPrice: 1500000,
			IsOccupied:   false,
			DueDay:       5,
		})
	}
	return rooms
}

func detectLANIPv4() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 != nil && !ip4.IsLoopback() && ip4.IsPrivate() {
				return ip4.String()
			}
		}
	}
	return ""
}

func buildWebhookURL(domain string) string {
	d := strings.TrimRight(strings.TrimSpace(domain), "/")
	if d == "" {
		return ""
	}
	if !strings.HasPrefix(d, "http://") && !strings.HasPrefix(d, "https://") {
		d = "https://" + d
	}
	return d + "/api/webhook/gateway"
}

// startRetentionCleaner permanently deletes uploaded proof images older than 6 months (180 days).
func startRetentionCleaner(store *db.Store, media *storage.MediaStore) func() {
	runOnce := func() {
		now := time.Now().UTC()
		expired, err := store.ListExpiredProofMedia(now)
		if err != nil {
			log.Printf("retention scan error: %v", err)
			return
		}
		deleted := 0
		for _, p := range expired {
			if err := media.Delete(p.FilePath); err != nil {
				log.Printf("retention delete file error id=%d: %v", p.ID, err)
				continue
			}
			if err := store.MarkProofMediaDeleted(p.ID, now); err == nil {
				deleted++
			}
		}
		if deleted > 0 {
			log.Printf("retention cleanup: permanently deleted %d proof image(s) older than 6 months", deleted)
		}
	}

	stop := make(chan struct{})
	go func() {
		runOnce()
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				runOnce()
			case <-stop:
				return
			}
		}
	}()
	return func() { close(stop) }
}

// startDueReminderScheduler sends daily D-3 WhatsApp reminders at 09:00 WIB (Asia/Jakarta).
func startDueReminderScheduler(store *db.Store, v *vault.Store, notifier *notify.FonnteClient, domain string) func() {
	if notifier == nil || !notifier.Enabled() {
		return func() {}
	}
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		loc = time.FixedZone("WIB", 7*3600)
	}
	nextRun := func(now time.Time) time.Duration {
		nowWIB := now.In(loc)
		target := time.Date(nowWIB.Year(), nowWIB.Month(), nowWIB.Day(), 9, 0, 0, 0, loc)
		if !nowWIB.Before(target) {
			target = target.AddDate(0, 0, 1)
		}
		return target.Sub(nowWIB)
	}

	stop := make(chan struct{})
	go func() {
		for {
			wait := nextRun(time.Now())
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				sent, err := notify.RunDueD3Reminders(ctx, store, v, notifier, domain, time.Now())
				cancel()
				if err != nil {
					log.Printf("due reminder scheduler error: %v", err)
				} else if sent > 0 {
					log.Printf("due reminder scheduler: sent %d D-3 WhatsApp reminder(s)", sent)
				}
			case <-stop:
				timer.Stop()
				return
			}
		}
	}()
	return func() { close(stop) }
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
}
