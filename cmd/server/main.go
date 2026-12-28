package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/gin-gonic/gin"

	"opk-whatsapp-ai/internal/app"
	"opk-whatsapp-ai/internal/billing"
	"opk-whatsapp-ai/internal/config"
	"opk-whatsapp-ai/internal/conversation"
	"opk-whatsapp-ai/internal/dedupe"
	"opk-whatsapp-ai/internal/handlers"
	"opk-whatsapp-ai/internal/llm"
	"opk-whatsapp-ai/internal/monitor"
	"opk-whatsapp-ai/internal/paystack"
	"opk-whatsapp-ai/internal/queue"
	"opk-whatsapp-ai/internal/users"
)

const (
	// shutdownGrace is how long a stopping server keeps answering messages
	// it already accepted. Keep it under the platform's stop timeout (ECS
	// default 30s). Jobs still unanswered after it stay in SQS; with the
	// memory queue they are lost.
	shutdownGrace = 25 * time.Second

	// claimLease is how long a worker's claim on a message lasts. It must
	// exceed the reply timeout; set the SQS visibility timeout a little
	// above it (5 minutes).
	claimLease = handlers.WhatsAppReplyTimeout + time.Minute

	// firstAttemptWait is the longest the workers wait at startup for every
	// organization's first connection attempt.
	firstAttemptWait = 20 * time.Second
)

// version is set at build time: -ldflags "-X main.version=<git commit>".
var version = "dev"

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Load configuration: %v", err)
	}
	log.Printf("Version %s", version)

	// Message outcomes for the dashboard. If the file can't be opened they
	// are kept in memory instead.
	mon := monitor.Open(cfg.MonitorDB)
	defer mon.Close()

	stop, cancelSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancelSignals()

	llmClient := llm.NewClient(cfg.OpenRouterAPIKey, cfg.OpenRouterBaseURL, cfg.OpenRouterModel)

	// Organizations are prepared without touching their data sources, so a
	// source that is down never stops the service: its organization keeps
	// retrying in the background while the others run.
	var orgs []*app.Org
	for _, oc := range cfg.Orgs {
		org, err := app.NewOrg(oc, llmClient, cfg.WhatsAppAPIVersion)
		if err != nil {
			log.Fatalf("Set up organization: %v", err)
		}
		org.OnStatusChange(func(up bool, cause error) { mon.OrgChanged(org.ID, up, cause) })
		orgs = append(orgs, org)
	}

	monitorCtx, stopMonitors := context.WithCancel(context.Background())
	defer stopMonitors()
	go mon.Run(monitorCtx)
	for _, o := range orgs {
		go o.Monitor(monitorCtx)
	}

	registry, err := app.NewRegistry(orgs)
	if err != nil {
		log.Fatalf("Register organizations: %v", err)
	}

	router := gin.Default()

	// Recent exchanges, so follow-up questions make sense. Memory only:
	// a restart starts everyone afresh.
	conversations := conversation.New(conversation.DefaultIdle)
	go conversations.Run(monitorCtx)

	var health []handlers.HealthOrg
	for _, o := range registry.All() {
		health = append(health, handlers.HealthOrg{ID: o.ID, Kind: o.SourceKind(), Check: o.Health})
	}
	handlers.NewHealthHandler(health).RegisterRoutes(router)

	chat := handlers.NewChatHandler(func(key string) (handlers.ChatOrg, bool) {
		o := registry.ByChatKey(key)
		if o == nil {
			return handlers.ChatOrg{}, false
		}
		return handlers.ChatOrg{ID: o.ID, Agent: o}, true
	}, conversations)
	chat.SetMonitor(mon)
	chat.RegisterRoutes(router)

	var (
		billingStore *billing.Store
		consumerDone = make(chan struct{})
		stopConsumer = func() {}
		memQueue     *queue.Memory
	)
	close(consumerDone) // replaced below when WhatsApp runs

	if cfg.WhatsAppEnabled {
		q, store, err := buildQueue(cfg)
		if err != nil {
			log.Fatalf("Set up message queue: %v", err)
		}
		memQueue, _ = q.(*queue.Memory)
		log.Printf("Message queue: %s; duplicate check: %s; %d workers, at most %d per organization", q.Kind(), store.Kind(), cfg.Workers, cfg.WorkersPerOrg)
		if store.Kind() == "memory" && q.Kind() == "sqs" {
			log.Printf("Warning: DEDUPE=memory is only safe with a single server; use DEDUPE=dynamodb when running several")
		}

		billingStore, err = openBilling(cfg)
		if err != nil {
			log.Fatalf("Open billing database: %v", err)
		}
		if billingStore != nil {
			defer billingStore.Close()
		}
		orgConfigs := map[string]config.OrgConfig{}
		for _, oc := range cfg.Orgs {
			orgConfigs[oc.ID] = oc
		}

		waOrgs := map[string]handlers.WhatsAppOrg{}
		var payOrgs []handlers.PaystackOrg
		for _, o := range registry.All() {
			if o.WhatsApp == nil {
				continue
			}
			wo := handlers.WhatsAppOrg{
				ID:        o.ID,
				Messenger: o.WhatsApp,
				Users:     o,
				AgentFor: func(u *users.User) (handlers.Responder, error) {
					return o.AgentFor(u)
				},
			}
			if oc := orgConfigs[o.ID]; oc.Billing != nil {
				svc := newBilling(oc, billingStore)
				wo.Billing = svc
				payOrgs = append(payOrgs, handlers.PaystackOrg{
					ID: o.ID, Secret: oc.Billing.PaystackSecretKey, Payments: svc, Messenger: o.WhatsApp,
				})
				log.Printf("Organization %q: parents subscribe (%d free days)", o.ID, oc.Billing.FreeDays)
			}
			waOrgs[o.PhoneNumberID] = wo
			log.Printf("Organization %q: WhatsApp number %s", o.ID, o.PhoneNumberID)
		}
		if len(payOrgs) > 0 {
			ph := handlers.NewPaystackHandler(payOrgs)
			ph.SetMonitor(mon)
			ph.RegisterRoutes(router)
			log.Println("Paystack webhook enabled at /webhook/paystack")
		}
		wa := handlers.NewWhatsAppHandler(waOrgs, q, cfg.WhatsAppVerifyToken, cfg.WhatsAppAppSecret, conversations)
		wa.SetMonitor(mon)
		wa.RegisterRoutes(router)
		log.Println("WhatsApp webhook enabled at /webhook/whatsapp")

		consumerCtx, cancel := context.WithCancel(context.Background())
		stopConsumer = cancel
		consumerDone = make(chan struct{})
		go func() {
			defer close(consumerDone)
			// The webhook takes messages at once; workers start once every
			// organization has tried to connect, so early messages are not
			// told "try later" just because their database was still
			// connecting.
			waitForFirstAttempts(consumerCtx, orgs, firstAttemptWait)
			queue.Consume(consumerCtx, q, store, queue.ConsumerOptions{
				Workers:     cfg.Workers,
				PerOrgLimit: cfg.WorkersPerOrg,
				Lease:       claimLease,
			}, wa.Process)
		}()
	} else {
		log.Println("WhatsApp not configured; webhook disabled")
		go waitForFirstAttempts(monitorCtx, orgs, firstAttemptWait)
	}

	registerAdmin(router, cfg, mon, registry, billingStore, conversations, memQueue)

	srv := &http.Server{
		Addr:              net.JoinHostPort(cfg.ListenHost, cfg.Port),
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("%s server starting on port %s with %d organization(s)", cfg.AgentName, cfg.Port, len(orgs))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Failed to start server: %v", err)
		}
	}()

	<-stop.Done()
	log.Println("Shutting down: no longer accepting requests")

	deadline := time.Now().Add(shutdownGrace)
	shutdownCtx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()

	// Stop taking webhooks first, so nothing new is queued, then let the
	// workers finish what was already accepted.
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP shutdown: %v", err)
	}
	stopConsumer()

	select {
	case <-consumerDone:
		log.Println("Shutdown complete")
	case <-shutdownCtx.Done():
		left := 0
		if memQueue != nil {
			left = memQueue.Len()
		}
		log.Printf("Shutdown grace period ended with messages still in progress (%d waiting in the memory queue are lost)", left)
	}
}

// waitForFirstAttempts waits until every organization has made its first
// connection attempt, at most limit or until ctx is done, then logs the
// organizations still unconnected (they keep retrying).
func waitForFirstAttempts(ctx context.Context, orgs []*app.Org, limit time.Duration) {
	deadline := time.After(limit)
wait:
	for _, o := range orgs {
		select {
		case <-o.FirstAttempt():
		case <-deadline:
			break wait
		case <-ctx.Done():
			return
		}
	}
	for _, o := range orgs {
		if !o.Available() {
			log.Printf("Organization %q: running without its data source; its users are told to try later until it connects", o.ID)
		}
	}
}

// registerAdmin serves the monitoring dashboard at /admin when ADMIN_TOKEN
// is set.
func registerAdmin(router *gin.Engine, cfg *config.Config, mon *monitor.Monitor, registry *app.Registry,
	billingStore *billing.Store, conversations *conversation.Store, memQueue *queue.Memory) {
	if len(cfg.AdminToken) < 16 {
		if cfg.AdminToken != "" {
			log.Printf("Dashboard disabled: ADMIN_TOKEN must be at least 16 characters")
		} else {
			log.Printf("Dashboard disabled: set ADMIN_TOKEN to enable /admin")
		}
		return
	}

	src := handlers.AdminSources{
		Orgs: func() []handlers.AdminOrg {
			var out []handlers.AdminOrg
			for _, o := range registry.All() {
				oc, st := o.Config(), o.Status()
				out = append(out, handlers.AdminOrg{
					ID: o.ID, Name: o.Name, Profile: oc.Profile, Source: oc.DataSource,
					Up: o.Available(), Since: unixMilli(st.Since),
					LastError: st.LastError, LastErrorAt: unixMilli(st.LastErrorAt), LastCheck: unixMilli(st.LastCheck),
					WhatsApp: oc.HasWhatsApp(), PhoneNumberID: oc.WhatsAppPhoneNumberID,
					ChatAPI: oc.ChatAPIKey != "", Billing: oc.Billing != nil, StaffRoles: oc.StaffRoles,
				})
			}
			return out
		},
		System: func() map[string]any {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			sys := map[string]any{
				"version":               version,
				"started":               mon.Started().UnixMilli(),
				"model":                 cfg.OpenRouterModel,
				"workers":               cfg.Workers,
				"workers_per_org":       cfg.WorkersPerOrg,
				"conversations":         conversations.Len(),
				"memory_mb":             ms.Alloc / (1 << 20),
				"monitoring_persistent": mon.Persistent,
			}
			if memQueue != nil {
				sys["queue_waiting"] = memQueue.Len()
			}
			return sys
		},
	}
	if billingStore != nil {
		freeDays := map[string]int{}
		for _, oc := range cfg.Orgs {
			if oc.Billing != nil {
				freeDays[oc.ID] = oc.Billing.FreeDays
			}
		}
		src.Billing = func(ctx context.Context, since time.Time) ([]billing.OrgStats, error) {
			return billingStore.Stats(ctx, since, time.Now(), freeDays)
		}
	}
	handlers.NewAdminHandler(cfg.AdminToken, mon, src).RegisterRoutes(router)
	log.Println("Dashboard enabled at /admin")
}

func unixMilli(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// openBilling opens the subscription database when any organization
// charges its parents.
func openBilling(cfg *config.Config) (*billing.Store, error) {
	for _, oc := range cfg.Orgs {
		if oc.Billing != nil {
			return billing.OpenStore(cfg.BillingDB)
		}
	}
	return nil, nil
}

func newBilling(oc config.OrgConfig, store *billing.Store) *billing.Service {
	b := oc.Billing
	plans := make([]billing.Plan, len(b.Plans))
	for i, p := range b.Plans {
		plans[i] = billing.Plan{ID: p.ID, Label: p.Label, Amount: billing.ToMinor(p.Amount), Days: p.Days}
	}
	return billing.New(billing.Config{
		OrgID:        oc.ID,
		OrgName:      oc.Name,
		FreeDays:     b.FreeDays,
		Currency:     b.Currency,
		Plans:        plans,
		MonthlyLimit: b.MonthlyLimit,
		EmailDomain:  b.EmailDomain,
		Location:     oc.Location,
	}, store, paystack.NewClient(b.PaystackSecretKey, ""))
}

// buildQueue creates the message queue and duplicate store from the
// configuration.
func buildQueue(cfg *config.Config) (queue.Queue, dedupe.Store, error) {
	var (
		q     queue.Queue
		store dedupe.Store
	)

	if cfg.Queue == "sqs" || cfg.Dedupe == "dynamodb" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// Region and credentials come from the standard AWS sources
		// (AWS_REGION, the ECS task role, ~/.aws, ...).
		awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
		if err != nil {
			return nil, nil, err
		}
		if cfg.Queue == "sqs" {
			q = queue.NewSQS(sqs.NewFromConfig(awsCfg), cfg.SQSQueueURL)
		}
		if cfg.Dedupe == "dynamodb" {
			store = dedupe.NewDynamoDB(dynamodb.NewFromConfig(awsCfg), cfg.DedupeTable)
		}
	}

	if q == nil {
		q = queue.NewMemory(1000)
	}
	if store == nil {
		store = dedupe.NewMemory()
	}
	return q, store, nil
}
