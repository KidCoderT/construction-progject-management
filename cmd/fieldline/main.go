// Command fieldline runs the Fieldline server and its admin tasks.
package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"fieldline/internal/api"
	"fieldline/internal/auth"
	"fieldline/internal/db"
	"fieldline/internal/mail"
	"fieldline/internal/store"
	"fieldline/internal/telegram"
	"fieldline/web"
)

const usage = `Usage: fieldline <command>

  serve                                       Run the web server (default)
  migrate                                     Apply database migrations
  user create [--superadmin] [--name N] <username> <email>
                                              Create an account, a member unless --superadmin
                                              (the first account is always a superadmin)
  user reset-password <username|email>       Set a new password and sign the user out everywhere
  workspace create <name> <username|email>    Give an account a workspace (no slots until paid)
  workspace set-owner <workspace> <username|email>
                                              Hand a workspace and all its projects to someone
  workspace pay <workspace> --slots N --storage-gb N [--amount A] [--currency C]
                [--method M] [--reference R] [--note N] [--received YYYY-MM-DD]
                                              Record a payment (by workspace id or name)
  seed [--demo-password P]                    Fill the database with demo projects (re-runnable); with
                                              --demo-password, also the demo cast (anita, vikram, ravi,
                                              imran, joseph, sunita, deepak, farah), all with password P
  mail test <to-address>                      Send one test email with the configured Gmail account
  telegram connect-ops                        Link your Telegram chat to the developer alerts bot

Configuration comes from the environment or a .env file:
  HOST, PORT, APP_ORIGIN, DATABASE_URL, FILES_DIR, FILES_MAX_BYTES
  GMAIL_ACCOUNT, APP_PASSWORD (invitation and assignment email; unset disables sending)
  TELEGRAM_BOT_TOKEN (client notifications bot), TELEGRAM_OPS_TOKEN (developer alerts bot)
  TZ (local time zone for the 08:00 reminders, e.g. Asia/Kolkata)
`

type config struct {
	host, port, origin, databaseURL, filesDir string
	filesMaxBytes                             int64
	gmailAccount, appPassword                 string
	telegramToken, opsToken, ipHeader         string
}

func loadConfig() (config, error) {
	loadDotEnv(".env")
	c := config{
		host:          env("HOST", "127.0.0.1"),
		port:          env("PORT", "3000"),
		origin:        strings.TrimRight(env("APP_ORIGIN", "http://localhost:5173"), "/"),
		databaseURL:   env("DATABASE_URL", "postgres://postgres@127.0.0.1:5432/fieldline?sslmode=disable"),
		filesDir:      env("FILES_DIR", "./data/files"),
		gmailAccount:  env("GMAIL_ACCOUNT", ""),
		appPassword:   env("APP_PASSWORD", ""),
		telegramToken: env("TELEGRAM_BOT_TOKEN", ""),
		opsToken:      env("TELEGRAM_OPS_TOKEN", ""),
		ipHeader:      env("CLIENT_IP_HEADER", ""),
	}
	// Set here, not left to the runtime: TZ may come from .env, and Go on
	// Windows ignores it.
	if tz := env("TZ", ""); tz != "" {
		loc, err := time.LoadLocation(tz)
		if err != nil {
			return c, fmt.Errorf("TZ: %w", err)
		}
		time.Local = loc
	}
	if c.telegramToken != "" && c.telegramToken == c.opsToken {
		return c, errors.New("TELEGRAM_BOT_TOKEN and TELEGRAM_OPS_TOKEN must be two different bots")
	}
	maxBytes, err := strconv.ParseInt(env("FILES_MAX_BYTES", "26214400"), 10, 64)
	if err != nil || maxBytes <= 0 {
		return c, errors.New("FILES_MAX_BYTES must be a positive number of bytes")
	}
	c.filesMaxBytes = maxBytes
	return c, nil
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"serve"}
	}
	if err := run(args); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	switch strings.Join(args[:min(2, len(args))], " ") {
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	case "mail test":
		if len(args) != 3 {
			return errors.New("usage: fieldline mail test <to-address>")
		}
		m := mail.New(cfg.gmailAccount, cfg.appPassword)
		if !m.Enabled() {
			return errors.New("GMAIL_ACCOUNT and APP_PASSWORD must be set")
		}
		if err := m.Send(mail.Message{To: args[2], Subject: "Fieldline email test", Text: "If you can read this, Fieldline can send email.\n"}); err != nil {
			return err
		}
		fmt.Println("sent to", args[2])
		return nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	database, err := db.Open(cfg.databaseURL)
	if err != nil {
		return err
	}
	defer database.Close()
	st := store.New(database, cfg.filesDir, cfg.origin)

	switch args[0] {
	case "serve":
		return serve(ctx, cfg, database, st)
	case "migrate":
		applied, err := database.Migrate(ctx)
		for _, name := range applied {
			fmt.Println("applied", name)
		}
		if err == nil && len(applied) == 0 {
			fmt.Println("database is up to date")
		}
		return err
	}
	if pending, _ := database.Pending(ctx); pending {
		return errors.New("database is not migrated; run: fieldline migrate")
	}
	switch {
	case len(args) >= 2 && args[0] == "user" && args[1] == "create":
		return userCreate(ctx, st, args[2:])
	case len(args) == 4 && args[0] == "workspace" && args[1] == "create":
		w, err := st.CreateWorkspace(ctx, nil, args[2], args[3])
		if err == nil {
			fmt.Printf("Created workspace %q (%s) for %s. Record a payment to give it project slots and storage.\n", w.Name, w.ID, w.OwnerEmail)
		}
		return err
	case len(args) == 4 && args[0] == "workspace" && args[1] == "set-owner":
		w, u, err := st.SetWorkspaceOwner(ctx, nil, args[2], args[3])
		if err == nil {
			fmt.Printf("%s now owns %q and is primary owner of its %d projects.\n", u.Username, w.Name, w.Projects)
		}
		return err
	case len(args) >= 3 && args[0] == "workspace" && args[1] == "pay":
		return workspacePay(ctx, st, args[2], args[3:])
	case len(args) == 2 && args[0] == "telegram" && args[1] == "connect-ops":
		if cfg.opsToken == "" {
			return errors.New("set TELEGRAM_OPS_TOKEN first (the token @BotFather gave you for the alerts bot)")
		}
		if err := telegram.ConnectOps(ctx, &telegram.Bot{Token: cfg.opsToken}, st, func(s string) { fmt.Println(s) }); err != nil {
			return err
		}
		fmt.Println("Connected. Restart the server to start sending alerts.")
		return nil
	case len(args) == 3 && args[0] == "user" && args[1] == "reset-password":
		password, err := readPassword()
		if err != nil {
			return err
		}
		u, err := st.SetPassword(ctx, args[2], password)
		if err == nil {
			fmt.Printf("Password updated for %s; all their sessions were signed out.\n", u.Username)
		}
		return err
	case args[0] == "seed":
		return seed(ctx, cfg, st, args[1:])
	}
	fmt.Print(usage)
	return fmt.Errorf("unknown command %q", strings.Join(args, " "))
}

func serve(ctx context.Context, cfg config, database *db.DB, st *store.Store) error {
	if pending, _ := database.Pending(ctx); pending {
		return errors.New("database is not migrated; run: fieldline migrate")
	}
	if err := os.MkdirAll(cfg.filesDir, 0o750); err != nil {
		return err
	}
	stopAlerts := startOpsAlerts(ctx, cfg, st)
	defer stopAlerts()
	go purgeDeleted(ctx, st)
	var botName string
	var deliver func(store.Notice)
	if cfg.telegramToken != "" {
		bot := &telegram.Bot{Token: cfg.telegramToken}
		if name, err := bot.Username(ctx); err != nil {
			slog.Error("Telegram client bot disabled: check TELEGRAM_BOT_TOKEN", "err", err)
		} else {
			botName = name
			telegram.ServeClient(ctx, bot, &telegram.Client{Store: st, MaxBytes: cfg.filesMaxBytes, Download: bot.Download})
			deliver = func(n store.Notice) { go telegram.Deliver(bot, st, n) }
		}
	}
	mailer := mail.New(cfg.gmailAccount, cfg.appPassword)
	st.OnNotice(api.Notices(st, mailer, deliver))
	handler := api.New(api.Options{Store: st, Origin: cfg.origin, FilesMaxBytes: cfg.filesMaxBytes, Web: web.FS(),
		Mailer: mailer, TelegramBot: botName, IPHeader: cfg.ipHeader, CheckMailDomain: checkMailDomain})
	srv := &http.Server{
		Addr:              net.JoinHostPort(cfg.host, cfg.port),
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		// Generous body/response limits: site crews upload photos over slow mobile links.
		ReadTimeout:  5 * time.Minute,
		WriteTimeout: 5 * time.Minute,
		IdleTimeout:  2 * time.Minute,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	slog.Info("Fieldline listening", "url", "http://"+srv.Addr+"/projects/", "origin", cfg.origin)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// purgeDeleted removes notes and files deleted more than store.RestoreWindow
// ago, at start and then hourly, until ctx ends.
func purgeDeleted(ctx context.Context, st *store.Store) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		if err := st.PurgeDeleted(ctx, time.Now().Add(-store.RestoreWindow)); err != nil && ctx.Err() == nil {
			slog.Error("purging deleted notes and files failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

var errNoMail = errors.New("domain can't receive mail")

func checkMailDomain(ctx context.Context, domain string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if !receivesMail(ctx, domain, net.DefaultResolver.LookupMX, net.DefaultResolver.LookupHost) {
		return errNoMail
	}
	return nil
}

// receivesMail is false only when DNS says so: a null MX record (host "."),
// or no MX and no address records. A failed lookup counts as true, so an
// outage never blocks an invite.
func receivesMail(ctx context.Context, domain string,
	lookupMX func(context.Context, string) ([]*net.MX, error),
	lookupHost func(context.Context, string) ([]string, error)) bool {
	mx, err := lookupMX(ctx, domain)
	if len(mx) > 0 {
		return len(mx) > 1 || mx[0].Host != "."
	}
	if err != nil && !dnsNotFound(err) {
		return true
	}
	hosts, err := lookupHost(ctx, domain)
	return len(hosts) > 0 || err != nil && !dnsNotFound(err)
}

func dnsNotFound(err error) bool {
	var e *net.DNSError
	return errors.As(err, &e) && e.IsNotFound
}

// startOpsAlerts sends error logs to the developer's Telegram chat, plus a
// message on start and on clean shutdown. A crash shows up as a start
// without a stop before it. The returned func sends the stop message.
func startOpsAlerts(ctx context.Context, cfg config, st *store.Store) func() {
	if cfg.opsToken == "" {
		return func() {}
	}
	chat, err := telegram.OpsChat(ctx, st)
	if err != nil || chat == 0 {
		slog.Warn("TELEGRAM_OPS_TOKEN is set but no chat is connected; run: fieldline telegram connect-ops", "err", err)
		return func() {}
	}
	ops := &telegram.Bot{Token: cfg.opsToken}
	slog.SetDefault(slog.New(telegram.NewAlerts(slog.NewTextHandler(os.Stderr, nil), ops, chat)))
	host, _ := os.Hostname()
	say := func(text string) {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := ops.Send(c, chat, text); err != nil {
			slog.Warn("ops message failed", "err", err)
		}
	}
	say("✅ Fieldline started on " + host + "\n" + cfg.origin)
	return func() { say("⏹ Fieldline stopped on " + host) }
}

func userCreate(ctx context.Context, st *store.Store, args []string) error {
	fs := flag.NewFlagSet("user create", flag.ContinueOnError)
	superadmin := fs.Bool("superadmin", false, "grant superadmin")
	name := fs.String("name", "", "display name (defaults to the username)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("usage: fieldline user create [--superadmin] [--name N] <username> <email>")
	}
	role := store.Member
	if n, err := st.CountUsers(ctx); err != nil {
		return err
	} else if *superadmin || n == 0 {
		role = store.Superadmin
	}
	password, err := readPassword()
	if err != nil {
		return err
	}
	u, err := st.CreateUser(ctx, store.NewUser{Username: fs.Arg(0), Email: fs.Arg(1), Name: cmp.Or(*name, fs.Arg(0)), Password: password, Role: role})
	if err == nil {
		fmt.Printf("Created %s (%s). Sign in at APP_ORIGIN/projects/.\n", u.Username, u.PlatformRole)
	}
	return err
}

// seed loads the demo projects and, with --demo-password, the demo cast.
func seed(ctx context.Context, cfg config, st *store.Store, args []string) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	demoPassword := fs.String("demo-password", "", "also create the demo cast of clients, managers and tradespeople, all with this password")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: fieldline seed [--demo-password <password>]")
	}
	if *demoPassword != "" {
		if err := auth.ValidatePassword(*demoPassword); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(cfg.filesDir, 0o750); err != nil {
		return err
	}
	summary, err := st.SeedDemo(ctx)
	if err != nil {
		return err
	}
	fmt.Println(summary)
	if *demoPassword == "" {
		return nil
	}
	summary, err = st.SeedCast(ctx, *demoPassword)
	if err == nil {
		fmt.Println(summary)
	}
	return err
}

// workspacePay records a payment. Amounts are in major units (25000.50) and
// storage in GB, as on the System page.
func workspacePay(ctx context.Context, st *store.Store, workspace string, args []string) error {
	fs := flag.NewFlagSet("workspace pay", flag.ContinueOnError)
	slots := fs.Int64("slots", 0, "project slots granted (negative to correct)")
	storageGB := fs.Float64("storage-gb", 0, "storage granted in GB (negative to correct)")
	amount := fs.Float64("amount", 0, "amount received, e.g. 25000.50")
	in := store.PaymentInput{}
	fs.StringVar(&in.Currency, "currency", "INR", "three-letter currency code")
	fs.StringVar(&in.Method, "method", "comp", strings.Join(store.PaymentMethods, ", "))
	fs.StringVar(&in.Reference, "reference", "", "bank or UPI reference, cheque number")
	fs.StringVar(&in.Note, "note", "", "internal note")
	fs.StringVar(&in.ReceivedOn, "received", "", "date received, YYYY-MM-DD (default today)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: fieldline workspace pay <workspace> --slots N --storage-gb N [--amount A] [--method M] ...")
	}
	// Checked as floats: NaN, infinities and huge values don't survive int64().
	if !(math.Abs(*amount*100) <= store.MaxAmountMinor) || !(math.Abs(*storageGB*(1<<30)) <= store.MaxStorageBytes) {
		return errors.New("--amount and --storage-gb must be finite numbers within what one payment can record")
	}
	in.Slots, in.StorageBytes, in.AmountMinor = *slots, int64(math.Round(*storageGB*(1<<30))), int64(math.Round(*amount*100))
	p, err := st.RecordPayment(ctx, nil, workspace, in)
	if err == nil {
		fmt.Printf("Recorded payment %s: %+d slots, %+.2f GB.\n", p.ID, p.Slots, float64(p.StorageBytes)/(1<<30))
	}
	return err
}

// readPassword prompts twice on a terminal, or reads one line from piped stdin.
func readPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return "", errors.New("pipe the password on stdin or run in a terminal")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	ask := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	first, err := ask("Password (12–128 characters): ")
	if err != nil {
		return "", err
	}
	second, err := ask("Repeat password: ")
	if err != nil {
		return "", err
	}
	if first != second {
		return "", errors.New("passwords do not match")
	}
	return first, nil
}

// loadDotEnv sets KEY=VALUE lines from path without overriding the real environment.
func loadDotEnv(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if quoted := len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0]; quoted {
			value = value[1 : len(value)-1]
		} else if i := strings.Index(" "+value, " #"); i >= 0 { // dotenv: unquoted # starts a comment
			value = strings.TrimSpace(value[:max(0, i-1)])
		}
		if _, set := os.LookupEnv(key); !set {
			os.Setenv(key, value)
		}
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
