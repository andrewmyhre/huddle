package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/app"
	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/files/brokerclient"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/integrations"
	emailkind "github.com/andrewmyhre/huddle/integrations/email"
	"github.com/andrewmyhre/huddle/integrations/github"
	intvolumes "github.com/andrewmyhre/huddle/integrations/volumes"
	huddlemail "github.com/andrewmyhre/huddle/mail"
	"github.com/andrewmyhre/huddle/mcpclient"
	"github.com/andrewmyhre/huddle/roles"
	"github.com/andrewmyhre/huddle/secretbox"
	"github.com/andrewmyhre/huddle/server"
	"github.com/andrewmyhre/huddle/settings"
	"github.com/andrewmyhre/huddle/skills"
	"github.com/andrewmyhre/huddle/volumes"
	"github.com/jackc/pgx/v5/pgxpool"
)

// serviceName is app.Options.Name: the binary, the OpenAPI title, and the
// "service" field on every log line (what the Grafana dashboards filter on).
const serviceName = "huddle-go"

// cookiePrefix is app.Options.CookiePrefix: the huddle_session and
// huddle_oauth_state cookies and the huddle:session: and huddle:signin: Redis
// keys huddle-go has always used.
const cookiePrefix = "huddle"

// buildTimeout bounds the reads wiring.build makes before the server
// listens: the bootstrap claim, the reserved-slug warning and the first read
// of the blocked users.
const buildTimeout = 30 * time.Second

// newProvisioner builds the project volumes from the pod's ServiceAccount.
// A variable so a test can run build without a cluster.
var newProvisioner = func(cfg volumes.Config) (server.ProjectVolumes, error) {
	return volumes.InCluster(cfg)
}

// wiring is huddle-go's side of app.Options: the settings it declares, the
// Access its Guard and middleware read, and what its hooks share. Core runs
// the hooks in a fixed order: Settings when the command tree is built,
// then, under serve, its own connections and migrations, Guard, Routes and
// Run; under openapi, Guard and Routes with stand-in stores and no Run. A
// wiring is built for one command tree.
type wiring struct {
	set    settings.Set
	access *server.Access

	// adminSub is core's HUDDLE_ADMIN_SUB, which core binds as the Admin but
	// does not hand to the app; refuseBadConfig reads it from the same flag
	// and variable core does, so NewEnforcer's bootstrap claim (db.AdoptEnforcer)
	// can be recorded.
	adminSub string

	// Set by build, which Guard runs: what the routes, the Guard and Run use.
	cfg      settings.Config
	d        deps
	gate     *server.SignInGate
	buildErr error
}

func newWiring() *wiring {
	return &wiring{access: server.NewAccess()}
}

// options is huddle-go's app.Options.
func (w *wiring) options() app.Options {
	return app.Options{
		Name:         serviceName,
		Version:      version,
		EnvPrefix:    settings.EnvPrefix,
		CookiePrefix: cookiePrefix,
		Roles:        roles.Roles(),
		Resources:    roles.Resources(),
		Migrations:   db.AppMigration().FS,
		Settings:     w.set.Declare,
		Guard: func(cd app.Deps) coreserver.Guard {
			w.build(cd)
			return w.access.Guard()
		},
		Middleware: w.access.Middleware(),
		SignIn: func(ctx context.Context, id server.Identity) error {
			if w.gate == nil {
				return errors.New("sign-in is not wired: no database")
			}
			return w.gate.SignIn(ctx, id)
		},
		OnSignedIn: func(ctx context.Context, id server.Identity) {
			if w.gate != nil {
				w.gate.OnSignedIn(ctx, id)
			}
		},
		APIPrefix:          server.APIPrefix,
		SkipBuiltins:       []string{"me"},
		PolicyWriteTimeout: db.PolicyWriteTimeout,
		Routes: func(r *coreserver.Router, _ app.Deps) error {
			if w.buildErr != nil {
				return w.buildErr
			}
			return registerRoutes(server.Adopt(r, w.access), w.d)
		},
		Run: func(ctx context.Context, rd app.RunDeps) error {
			return runBackground(ctx, w.d, w.cfg, rd.Log)
		},
	}
}

// refuseBadConfig makes serve check its configuration before core connects
// to anything: the settings and their cross-field rules, and what a
// database needs (a credentials key that decodes) or project volumes need
// (a database). Core's Options.Settings has no validation hook, and the
// resolved values exist only once cobra has parsed the flags, so this runs
// as serve's PreRunE. It also reads core's admin_sub, which build needs.
func (w *wiring) refuseBadConfig(root *cobra.Command) {
	serve, _, err := root.Find([]string{"serve"})
	if err != nil || serve.Name() != "serve" {
		panic("core's root command has no serve command") // a programming error
	}
	serve.PreRunE = func(cmd *cobra.Command, _ []string) error {
		if !w.set.Declared() {
			return nil // the options were refused; serve returns why
		}
		cfg, err := w.set.Load()
		if err != nil {
			return err
		}
		w.adminSub = coreSetting(cmd.Flags(), "admin-sub", settings.AdminSubKey)
		dsn := coreSetting(cmd.Flags(), "database-dsn", settings.DatabaseDSNKey)
		if _, err := checkStartup(cfg, dsn != ""); err != nil {
			return err
		}
		// IMM-3120: refuse to run ahead of the platform chart.
		if err := refusePlatformTooOld(cmd.Context()); err != nil {
			return err
		}
		if dsn == "" {
			return nil
		}
		// Core migrates without calling db.Migrate, so its old-ledger guard
		// must run here, before core connects and creates anything.
		ctx, cancel := context.WithTimeout(cmd.Context(), buildTimeout)
		defer cancel()
		return db.RefuseOldLedger(ctx, dsn)
	}
}

// coreSetting is what core resolves for one of its own settings: the flag if
// it was set on the command line, else the environment variable, else empty
// (every core setting read here defaults to empty).
func coreSetting(fs *pflag.FlagSet, flag, key string) string {
	if f := fs.Lookup(flag); f != nil && f.Changed {
		return strings.TrimSpace(f.Value.String())
	}
	return strings.TrimSpace(os.Getenv(settings.Env(key)))
}

// retiredExtraStorageClassesEnv is the allow-list of project volume classes
// that IMM-3283 retired: the offer is now the cluster's classes, admitted by
// the platform and listed in the global Volumes classes.
const retiredExtraStorageClassesEnv = "HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES"

// warnRetiredExtraStorageClasses logs one warning when the retired variable is
// still set; its value is ignored.
func warnRetiredExtraStorageClasses(log *zap.Logger) {
	if _, ok := os.LookupEnv(retiredExtraStorageClassesEnv); ok {
		log.Warn(retiredExtraStorageClassesEnv + " is retired and ignored: project volume classes are the cluster's classes that the platform admits and the global Volumes classes list (Settings, Integrations, Volumes)")
	}
}

// checkStartup refuses the settings that need a database when there is none,
// and a credentials key that does not decode when there is one. It returns
// the box the key opens, nil without a database.
func checkStartup(cfg settings.Config, hasDB bool) (*secretbox.Box, error) {
	if cfg.VolumesEnabled && !hasDB {
		return nil, errors.New("project volumes are enabled (HUDDLE_VOLUMES_ENABLED) but HUDDLE_DATABASE_DSN is not set")
	}
	if !hasDB {
		return nil, nil
	}
	if cfg.CredentialsKey == "" {
		// Provider credentials live in the database, sealed with this key.
		return nil, errors.New("a database is configured (HUDDLE_DATABASE_DSN) but HUDDLE_CREDENTIALS_KEY is not set")
	}
	// Validate the key before touching the database, so a bad key
	// fails fast. The error never quotes the key.
	box, err := secretbox.FromBase64(cfg.CredentialsKey)
	if err != nil {
		return nil, fmt.Errorf("HUDDLE_CREDENTIALS_KEY: %w", err)
	}
	return box, nil
}

// specDeps is what the routes are registered over when the openapi command
// renders the document: stand-in stores that are never called (the APIs get
// no pool and no key). Core marks that command by giving its Deps no logger.
func specDeps(cd app.Deps) deps {
	return deps{
		sessions: cd.Sessions, authorizer: specOnlyAuthorizer{},
		providers:                server.NewProviderAPI(nil, nil, nil),
		projects:                 server.NewProjectAPI(nil, nil, nil, nil),
		organizations:            server.NewOrganizationAPI(nil, nil, nil, nil),
		admin:                    server.NewAdminAPI(nil, nil),
		invitations:              server.NewInvitationAPI(nil, nil, nil, nil),
		planner:                  server.NewHarnessPlanner(nil, nil, nil, nil),
		sessionAPI:               server.NewSessionAPI(nil, nil, nil),
		projectTokens:            server.NewProjectTokenAPI(nil, nil),
		organizationTokens:       server.NewOrganizationTokenAPI(nil, nil),
		installTokens:            server.NewInstallTokenAPI(nil, nil),
		personalTokens:           server.NewPersonalTokenAPI(nil, nil),
		projectSecrets:           server.NewProjectSecretAPI(nil, nil, nil, nil),
		projectMCP:               server.NewProjectMCPServerAPI(nil, nil),
		projectSkills:            server.NewProjectEffectiveSkillAPI(nil, nil),
		projectMCPOAuth:          mustMCPOAuth(),
		tieredMCP:                server.NewTieredMCPServerAPI(nil, nil),
		skills:                   server.NewSkillAPI(nil, nil),
		profiles:                 server.NewProfileAPI(nil, nil),
		workflows:                server.NewWorkflowAPI(nil, nil),
		workflowSteps:            server.NewWorkflowStepAPI(nil, nil),
		workflowRuns:             server.NewWorkflowRunAPI(nil, nil),
		tierRules:                server.NewTierPermissionRuleAPI(nil, nil),
		tierPermissionMode:       server.NewTierPermissionModeAPI(nil, nil),
		projectHuddleMail:        server.NewProjectHuddleMailAPI(nil, nil),
		projectBuiltinTools:      server.NewProjectBuiltinMCPToolsAPI(nil, nil),
		personalMCP:              server.NewPersonalMCPServerAPI(nil, nil),
		subscriptions:            server.NewClaudeSubscriptionAPI(nil, volumes.ClaudeAuthVolumeName, nil),
		claudeLogin:              server.NewClaudeLoginAPI(server.ClaudeSubscriptionLogins{}, "", nil),
		egressDiscovery:          server.NewEgressDiscoveryAPI(nil, nil, nil),
		projectEgress:            server.NewProjectEgressAPI(nil, nil, nil),
		projectKubeAccess:        server.NewProjectKubeAccessAPI("", false),
		projectInstructions:      server.NewProjectInstructionAPI(nil, nil),
		organizationInstructions: server.NewOrganizationInstructionAPI(nil, nil),
		personalMCPSwitches:      server.NewPersonalMCPSwitchAPI(nil, nil),
		organizationEmail:        server.NewOrganizationEmailAPI(nil, nil, nil),
		integrationEvents:        server.NewIntegrationEventsAPI(nil, nil, nil, nil),
		organizationIntegrations: server.NewOrganizationIntegrationsAPI(nil, nil, nil, nil),
		githubInstall:            server.NewGitHubInstallAPI(nil, nil, nil, nil),
		installIntegrations:      server.NewInstallIntegrationsAPI(nil, nil, nil, nil, "", nil),
		projectIntegrations:      server.NewProjectIntegrationsAPI(nil, nil, nil, nil),
		userIntegrations:         server.NewUserIntegrationsAPI(nil, nil, nil, nil),
		images:                   server.NewHarnessImageAPI(nil, "", "", "", nil),
		resourceCeiling:          server.NewResourceCeilingAPI(nil, nil),
		userSettings:             server.NewUserSettingsAPI(nil, nil),
		projectFiles:             server.NewProjectFilesAPI(nil, nil),
		users:                    server.NewUserAPI(nil, nil, nil, nil),
		adminUsers:               server.NewAdminUserAPI(nil, nil, nil, nil),
		adminVolumeClasses:       server.NewAdminVolumeClassesAPI(nil, nil),
		storage:                  server.NewStorageAPI(nil, nil, nil),
		directory:                server.NewDirectoryAPI(nil, nil),
		filesWrite:               server.NewFilesWriteAPI(nil, nil),
	}
}

// build is the Options.Guard hook: core has connected, migrated and built
// the enforcer, and is about to build the router. It builds everything the
// routes, the Guard, sign-in and Run use from core's Deps, and tells the
// Access what it holds. Guard cannot return an error, so a failure is kept
// in buildErr and returned by Routes, which runs next and stops startup
// before anything listens.
func (w *wiring) build(cd app.Deps) {
	w.cfg, w.d, w.gate, w.buildErr = settings.Default(), deps{}, nil, nil
	if cd.Log == nil {
		w.d = specDeps(cd)
	} else {
		w.buildErr = w.buildServing(cd)
	}
	configureAccess(w.access, w.d)
	if w.buildErr == nil {
		w.buildErr = w.wireView()
	}
}

// wireView gives the files API the view token key and the Access that
// re-checks ProjectFiles: Read on each request (IMM-2685). The key is derived
// from the credentials key, which a server with a database already requires,
// so there is no new Secret. Without a database the view route answers 503.
func (w *wiring) wireView() error {
	if w.d.projectFiles == nil || w.cfg.CredentialsKey == "" {
		return nil
	}
	key, err := server.ViewKey(w.cfg.CredentialsKey)
	if err != nil {
		return fmt.Errorf("HUDDLE_CREDENTIALS_KEY: %w", err)
	}
	w.d.projectFiles.WithView(key, w.access)
	return nil
}

// buildServing is build for a server that is about to serve. It does what
// serve's connect did after Redis and Postgres: project volumes, the
// runtime driver, the credentials key, and every store and API over the pool.
func (w *wiring) buildServing(cd app.Deps) error {
	cfg, err := w.set.Load()
	if err != nil {
		return err
	}
	w.cfg = cfg
	log := cd.Log
	warnRetiredExtraStorageClasses(log)
	hasDB := cd.Pool != nil
	box, err := checkStartup(cfg, hasDB)
	if err != nil {
		return err
	}
	d := deps{sessions: cd.Sessions, log: log}

	// Project volumes need the cluster's API, so they are built before the
	// stores: switched on outside a cluster, startup fails here, naming the
	// setting, rather than on the first project create.
	var vols server.ProjectVolumes
	if cfg.VolumesEnabled {
		k, err := newProvisioner(volumes.Config{
			Files:    volumes.Volume{StorageClass: cfg.FilesStorageClass, Size: cfg.FilesSize, AccessMode: cfg.FilesAccessMode},
			Sessions: volumes.Volume{StorageClass: cfg.SessionsStorageClass, Size: cfg.SessionsSize, AccessMode: cfg.SessionsAccessMode},
			// A Claude subscription's auth volume (IMM-2956).
			ClaudeAuth: volumes.Volume{StorageClass: cfg.ClaudeAuthStorageClass},
			// Harness pods can only mount claims in their own namespace.
			Namespace: cfg.AgentsNamespace,
		})
		if err != nil {
			return fmt.Errorf("HUDDLE_VOLUMES_ENABLED is true: %w", err)
		}
		vols = k
		if b, ok := vols.(builtinSetter); ok {
			b.SetBuiltin(resolveBuiltin)
		}
		// A class that retains its volumes would leave a deleted
		// subscription's credential on disk (IMM-2956): refuse it. A class
		// that cannot be read or does not exist is only warned about, so a
		// missing StorageClass permission never stops the server.
		if c, ok := vols.(interface{ CheckClaudeAuthClass(context.Context) error }); ok {
			cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := c.CheckClaudeAuthClass(cctx)
			cancel()
			switch {
			case errors.Is(err, volumes.ErrReclaimRetain):
				return fmt.Errorf("HUDDLE_CLAUDE_AUTH_STORAGE_CLASS: %w", err)
			case err != nil:
				log.Warn("the Claude auth storage class was not verified", zap.String("class", cfg.ClaudeAuthStorageClass), zap.Error(err))
			}
		}
		log.Info("project volumes are enabled",
			zap.String("files_storage_class", cfg.FilesStorageClass), zap.String("files_access_mode", cfg.FilesAccessMode), zap.String("files_size", cfg.FilesSize),
			zap.String("sessions_storage_class", cfg.SessionsStorageClass), zap.String("sessions_access_mode", cfg.SessionsAccessMode), zap.String("sessions_size", cfg.SessionsSize))
	} else if hasDB {
		log.Warn("project volumes are disabled: HUDDLE_VOLUMES_ENABLED is not true, so projects get no storage")
	}

	folders, err := newFilesBroker(cfg, log)
	if err != nil {
		return err
	}

	// The runtime driver, like the volumes, fails here outside a cluster
	// rather than on the first launch.
	rt, err := newRuntimeDriver(cfg, log)
	if err != nil {
		return err
	}
	d.runtime = rt
	log.Info("harness runtime driver", zap.String("driver", cfg.RuntimeDriver), zap.String("agents_namespace", cfg.AgentsNamespace))

	if d.discovery, err = newEgressDiscovery(cfg, log); err != nil {
		return err
	}

	if hasDB {
		if err := w.buildStores(&d, cd, cfg, box, vols, folders); err != nil {
			return err
		}
	}
	w.d = d
	return nil
}

// newEgressDiscovery builds egress discovery from the pod's ServiceAccount
// when HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY is on (settings.Load has
// already required the kubernetes driver), and nil otherwise. It reads
// nothing until runBackground starts it; without the ClusterRole its
// informers log the refusal and keep retrying, and the route answers 503.
func newEgressDiscovery(cfg settings.Config, log *zap.Logger) (*egress.Discovery, error) {
	if !cfg.KubeEgressDiscovery {
		log.Info("egress discovery is off: HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY is not true")
		return nil, nil
	}
	client, _, err := inCluster()
	if err != nil {
		return nil, fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY is true: %w", err)
	}
	log.Info("egress discovery is on")
	return egress.New(client, log), nil
}

// newFilesBroker builds the files broker client project create and delete
// call (IMM-2425). With HUDDLE_FILES_BROKER_URL unset it returns nil and says
// so once at info, and the projects skip the broker, so a deployment without
// the broker keeps working. settings.Load has already checked the URL and
// any token; a URL with no token also leaves it disabled (IMM-2450).
func newFilesBroker(cfg settings.Config, log *zap.Logger) (server.ProjectFolders, error) {
	if cfg.FilesBrokerURL == "" {
		if cfg.FilesToken != "" {
			log.Warn("HUDDLE_FILES_TOKEN is set but HUDDLE_FILES_BROKER_URL is not, so the files broker stays disabled")
		}
		log.Info("project files broker is disabled: HUDDLE_FILES_BROKER_URL is not set, so project delete skips it")
		return nil, nil
	}
	if cfg.FilesToken == "" {
		// The Secret is optional in the deploy manifests, so a pod can start
		// before the owner has created it. Without a token the broker would
		// refuse every call, so stay disabled: the files routes answer 503.
		log.Warn("HUDDLE_FILES_BROKER_URL is set but HUDDLE_FILES_TOKEN is empty, so the files broker stays disabled and the files routes answer 503")
		return nil, nil
	}
	c, err := brokerclient.New(brokerclient.Config{BaseURL: cfg.FilesBrokerURL, Token: cfg.FilesToken})
	if err != nil {
		return nil, fmt.Errorf("files broker: %w", err)
	}
	log.Info("project files broker is enabled", zap.String("url", cfg.FilesBrokerURL))
	return c, nil
}

// buildStores fills d with the stores and APIs over core's pool and
// enforcer, and the sign-in gate core calls through Options.SignIn.
func (w *wiring) buildStores(d *deps, cd app.Deps, cfg settings.Config, box *secretbox.Box, vols server.ProjectVolumes, folders server.ProjectFolders) error {
	log, pool := cd.Log, cd.Pool
	ctx, cancel := context.WithTimeout(context.Background(), buildTimeout)
	defer cancel()
	if cd.Enforcer == nil {
		return errors.New("core built no enforcer for the configured database")
	}
	// Core bound HUDDLE_ADMIN_SUB; the claim that the instance has had an
	// Admin is the app's to record (IMM-2246).
	e, err := db.AdoptEnforcer(ctx, pool, cd.Enforcer, w.adminSub)
	if err != nil {
		return err
	}
	// Stored global bindings of roles other than Admin grant nothing
	// (IMM-2254); only logged.
	server.WarnGlobalBindings(e, log)
	q := sqlc.New(pool)
	authz := newAuthorizer(e, q, pool)
	d.policy = e
	d.authorizer = authz
	d.roles = authz
	d.tokens = q
	d.slugs = q
	d.projectOrgs = q
	d.orgSlugs = q
	d.tokenRoles = authz
	// Rows made before slugs were reserved (IMM-2185); only logged.
	server.WarnReservedSlugs(ctx, d.orgSlugs, log)
	d.providers, err = server.NewProviderAPI(pool, box, log).WithPrivateCIDRs(cfg.ProviderPrivateCIDRs)
	if err != nil {
		return fmt.Errorf("providers: %w", err)
	}
	if _, err = d.providers.WithOrganizationPrivateCIDRs(cfg.OrgProviderPrivateCIDRs); err != nil {
		return fmt.Errorf("providers: %w", err)
	}
	if cfg.KubeLaunchEgress {
		private, err := server.ParseProviderPrivateCIDRs(cfg.ProviderPrivateCIDRs)
		if err != nil {
			return fmt.Errorf("providers: %w", err)
		}
		orgPrivate, err := server.ParseOrganizationProviderPrivateCIDRs(cfg.OrgProviderPrivateCIDRs)
		if err != nil {
			return fmt.Errorf("providers: %w", err)
		}
		d.providers.WithLaunchEgress(server.NewLaunchEgress(private, orgPrivate, log))
	}
	d.projects = server.NewProjectAPI(pool, authz, authz, log).WithListedModels(d.providers.ListedModels)
	d.organizations = server.NewOrganizationAPI(db.OrganizationStore{Queries: q, Pool: pool}, authz, authz, log).WithSignup(cfg.Signup).WithProjectDeleter(d.projects).WithPersonalOrganizations(db.OrganizationStore{Queries: q, Pool: pool})
	d.admin = server.NewAdminAPI(q, log)
	d.invitations = server.NewInvitationAPI(d.organizations, q, authz, log).WithMailer(invitationMailer(cfg, log))
	d.planner = server.NewHarnessPlanner(pool, d.providers, harnessKinds(cfg), log)
	attachments, err := server.NewAttachmentPolicy(cfg.AttachmentOrigins, cfg.AttachmentPrivateCIDRs)
	if err != nil {
		return fmt.Errorf("attachments: %w", err)
	}
	d.sessionAPI = server.NewSessionAPI(pool, d.planner, log).WithPermissionTimeout(cfg.PermissionTimeout).WithChildRetention(cfg.SessionsChildRetention).WithStartDeadline(cfg.KubeStartDeadline).WithAttachmentPolicy(attachments).WithActivityAccess(server.ActivityAccess{Authorizer: authz, Roles: authz}).WithProjectFiles(fileReaderOf(folders, log), server.ProjectFileAccess{Authorizer: authz, Roles: authz})
	d.projects.WithListingWake(d.sessionAPI.WakeListings)
	d.organizations.WithListingWake(d.sessionAPI.WakeListings)
	d.projectTokens = server.NewProjectTokenAPI(pool, log).WithAuthorizer(authz)
	d.organizationTokens = server.NewOrganizationTokenAPI(pool, log).WithAuthorizer(authz)
	// Install token events are audited in organization_audit_events under the
	// install organization (IMM-2839).
	d.installTokens = server.NewInstallTokenAPI(q, log).WithAuthorizer(authz).WithAudit(server.NewInstallTokenAuditWriter(q)).WithPool(pool)
	d.personalTokens = server.NewPersonalTokenAPI(q, log).WithPool(pool)
	// Project secrets (IMM-2461): sealed with the credentials key, opened
	// only into a session's launch.
	d.projectSecrets = server.NewProjectSecretAPI(pool, box, authz, log)
	d.sessionAPI.WithProjectSecrets(d.projectSecrets.LaunchEnv)
	// The MCP proxy (IMM-2675): the API calls a project's remote MCP servers
	// for its harnesses, so a pod never holds a credential. The client checks
	// every address with the registry's own block list. OAuth tokens
	// (IMM-2674) come from the OAuth API, wired below with mcpStore.SetOAuth.
	d.mcpStore = server.NewMCPStore(q, d.projectSecrets, log).WithTierHeaderSecrets(server.NewMCPTierHeaderSecrets(q, box))
	d.mcpClient = mcpclient.New(mcpclient.Options{CheckAddr: server.CheckMCPAddr, LookupHost: server.LookupMCPHost})
	d.sessionAPI.WithMCPServers(d.mcpStore.EnabledNames).WithMCPToolSelections(d.mcpStore.ToolSelections).SetMCPProxy(d.mcpStore, d.mcpClient)
	// The starter's personal servers (IMM-2747), attached by the launch rules.
	d.sessionAPI.WithPersonalMCPServers(d.mcpStore.PersonalLaunch)
	// The MCP server registry (IMM-2673) and its OAuth routes (IMM-2674).
	d.projectMCP = server.NewProjectMCPServerAPI(pool, log).WithRulesChanged(d.sessionAPI.RevokeRules).WithMCPChanged(d.sessionAPI.MCPChanged).WithMCPToolLister(d.mcpStore, d.mcpClient)
	// Skills (IMM-2878): every launch lists the project's resolved skills and
	// the hub stream serves their bundles; the project's effective list and
	// its switch-offs are routes.
	skillResolver := skills.NewResolver(pool)
	d.sessionAPI.WithSkills(skillResolver)
	d.projectSkills = server.NewProjectEffectiveSkillAPI(skillResolver, log)
	d.tieredMCP = server.NewTieredMCPServerAPI(pool, log).WithSecretBox(box).WithRulesChanged(d.sessionAPI.RevokeRules).WithMCPChanged(d.sessionAPI.MCPChanged)
	d.skills = server.NewSkillAPI(pool, log)
	d.profiles = server.NewProfileAPI(pool, log)
	d.workflows = server.NewWorkflowAPI(pool, log)
	d.workflowSteps = server.NewWorkflowStepAPI(pool, log)
	// The engine (IMM-3035) executes the runs; hub.go begins it once sessions run.
	stepRunner := server.NewSessionStepRunner(d.sessionAPI, pool)
	d.workflowEngine = server.NewWorkflowEngine(pool, stepRunner, stepRunner.MayHold, log)
	d.workflowRuns = server.NewWorkflowRunAPI(pool, log).WithRunner(d.workflowEngine).WithPermissionCheck(stepRunner.MayHold)
	d.tierRules = server.NewTierPermissionRuleAPI(pool, log).WithRuleDelivery(d.sessionAPI)
	d.tierPermissionMode = server.NewTierPermissionModeAPI(pool, log)
	d.projectHuddleMail = server.NewProjectHuddleMailAPI(pool, log).WithRulesChanged(d.sessionAPI.RevokeRules)
	d.sessionAPI.WithBuiltinToolSelection(d.mcpStore.BuiltinToolSelection)
	d.projectBuiltinTools = server.NewProjectBuiltinMCPToolsAPI(pool, log).WithToolLister(d.sessionAPI.BuiltinMCPTools)
	callback := cfg.MCPOAuthCallbackURL
	if callback == "" {
		log.Warn("connecting MCP servers is off: HUDDLE_MCP_OAUTH_CALLBACK_URL is not set, so there is no callback address")
	}
	if err := wireMCPOAuth(d, pool, box, cd.Sessions, authz, callback, log); err != nil {
		return err
	}
	// A personal server change reaches its owner's running sessions (IMM-2774).
	d.personalMCP.WithMCPChanged(d.sessionAPI.MCPChanged)
	// Egress discovery (IMM-2462): the route answers 503 while it is off.
	var source server.EgressDiscoverySource
	if d.discovery != nil {
		source = d.discovery
	}
	d.egressDiscovery = server.NewEgressDiscoveryAPI(pool, source, log)
	// The allow-list (IMM-2464): checked against discovery when an entry is
	// added, and resolved from it at every session launch. While
	// discovery is off, adding answers 503 and a launch gets a notice.
	var targets server.EgressTargets
	if d.discovery != nil {
		targets = d.discovery
	}
	d.projectInstructions = server.NewProjectInstructionAPI(pool, log)
	d.organizationInstructions = server.NewOrganizationInstructionAPI(pool, log)
	d.personalMCPSwitches = server.NewPersonalMCPSwitchAPI(pool, log).WithMCPChanged(d.sessionAPI.MCPChanged)
	// A user's own Claude subscriptions (IMM-2956): a registry, each with its
	// own auth volume. No credential is stored here; the launch planner reaches
	// it through OpenSubscription (IMM-2958). Without volumes a subscription
	// cannot be registered.
	d.subscriptions = server.NewClaudeSubscriptionAPI(pool, volumes.ClaudeAuthVolumeName, log)
	if cv, ok := vols.(server.ClaudeAuthVolumes); ok {
		d.subscriptions.WithVolumes(cv)
	}
	// Sessions run on a subscription through the same registry (IMM-2958):
	// opened for its owner on every launch and resume, marked signed out when
	// its login fails during a run.
	d.sessionAPI.WithSubscriptions(d.subscriptions)
	// An organization's email backend (IMM-2753); its secrets are sealed
	// with the same credentials key as the providers'.
	d.organizationEmail = server.NewOrganizationEmailAPI(pool, box, log)
	// The shared inbound webhook route (IMM-2997). No integration registers an
	// EventReceiver yet, so every kind answers 404 until one does.
	var integrationGlobal *integrations.GlobalConfig
	// Generic project volumes (IMM-3029): only where the cluster provisioner
	// exists; the global config then says whether they are on.
	extraKinds := volumesKinds(vols, func() *integrations.GlobalConfig { return integrationGlobal }, q, func(m string) { log.Warn(m) })
	// The email backend, an organization_integrations row (IMM-3005, IMM-3006),
	// still written only at /orgs/{orgID}/email.
	extraKinds = append(extraKinds, emailkind.New())
	integrationKinds, err := newIntegrationKinds(extraKinds...)
	if err != nil {
		return fmt.Errorf("integration kinds: %w", err)
	}
	// IMM-3146: the platform says which storage classes its claim policy
	// admits; the volumes kind refuses a save naming any other, and the
	// admin's class list marks them. Outside a cluster nothing is checked.
	if vk, err := integrationKinds.Get(intvolumes.Kind); err == nil {
		if k, ok := vk.(*intvolumes.Integration); ok {
			if client, own, cerr := inCluster(); cerr == nil {
				k.SetAdmission(newPlatformAdmission(client, own))
			}
			d.adminVolumeClasses = server.NewAdminVolumeClassesAPI(volumeClassCatalog{k: k}, log)
		}
	}
	d.integrationEvents = server.NewIntegrationEventsAPI(integrationKinds, q, nil, log)
	// Every launch and resume mounts what the kinds that implement
	// SessionMounter say the project has (IMM-3030); with no host, as the
	// volumes kind reads only its own stored config.
	d.sessionAPI.WithSessionMounters(integrationKinds, nil)
	// session.md lists the integrations the launch has (IMM-3054).
	d.sessionAPI.WithSessionIntegrations(server.NewSessionIntegrations(integrationKinds, q, log).WithGlobal(func() *integrations.GlobalConfig { return integrationGlobal }))
	// The read-only storage view (IMM-3153).
	if si, ok := vols.(volumes.StorageInspector); ok {
		if w, ok := vols.(interface{ SetWarn(func(string, error)) }); ok {
			w.SetWarn(func(vol string, err error) {
				log.Warn("storage view: read volume failed", zap.String("volume", vol), zap.Error(err))
			})
		}
		d.storage = server.NewStorageAPI(si, q, log)
	}
	// A session's repository workspace claim goes with the session (IMM-3041).
	if r, ok := vols.(volumes.SessionRepoRemover); ok {
		d.sessionAPI.WithRepoWorkspaces(r)
	}
	// Claims nothing mounts are released after the retention (IMM-3136).
	if l, ok := vols.(volumes.SessionRepoLister); ok {
		d.sessionAPI.WithReposRetention(cfg.SessionsReposRetention, l)
	}
	// An organization's integrations (IMM-2995): the table of compiled-in
	// integrations is empty until a story registers one, and their secrets are
	// sealed with the same credentials key.
	// Each kind's global config (deploy environment, never the database) is
	// read once here. A refused global config is logged without its values and
	// leaves that kind without global config; it does not stop the server.
	integrationGlobal = integrations.LoadGlobal(context.Background(), integrationKinds, os.Getenv, os.ReadFile)
	// GitHub (IMM-2980) is inert until the deployment supplies the App's global
	// config; a missing or refused config never stops startup.
	if i, err := integrationKinds.Get(integrations.KindGitHub); err == nil {
		if gh, ok := i.(*github.GitHub); ok {
			gh.SetRepoWorkspaceDefaults(cfg.RepoWorkspaceSize, cfg.RepoWorkspaceClass)
			gh.SetGlobal(func() (integrations.Config, bool) { return integrationGlobal.Config(integrations.KindGitHub) })
			// The webhook (IMM-2982) clears or flags an installation GitHub
			// reports deleted or suspended; the project links (IMM-2983) say
			// which projects follow a repository; the pull request and check events
			// of those projects are kept by the sink (IMM-2954).
			gh.WithInstallations(server.NewGitHubInstallations(pool)).WithLogger(log)
			// Which projects follow a repository (IMM-2983).
			gh.WithRepositoryLinks(server.NewGitHubRepositoryLinks(pool).WithLogger(log))
			gh.WithEventSink(server.NewGitHubPullRequests(pool, log))
			// Every launch and resume mints a token narrowed to the project's
			// linked repositories (IMM-3004).
			d.sessionAPI.WithGitHubAccess(server.NewGitHubSessionAccess(pool, gh, log))
		}
	}
	for _, problem := range integrationGlobal.Problems() {
		log.Warn("integration global config refused", zap.String("problem", problem))
	}
	d.organizationIntegrations = server.NewOrganizationIntegrationsAPI(pool, box, integrationKinds, log).WithGlobal(integrationGlobal).WithAuthorizer(d.authorizer)
	// The GitHub App install flow (IMM-2981) binds an installation to an
	// organization; it reads the deployment's App from the github kind.
	if i, err := integrationKinds.Get(integrations.KindGitHub); err == nil {
		if gh, ok := i.(*github.GitHub); ok {
			d.githubInstall = server.NewGitHubInstallAPI(pool, gh, d.authorizer, log)
		}
	}
	// The Admin sets a kind's global config from the UI (IMM-3040): stored,
	// sealed, loaded here and live on every save. The environment still wins.
	d.installIntegrations = server.NewInstallIntegrationsAPI(pool, box, integrationKinds, integrationGlobal, cfg.PublicURL, log)
	d.installIntegrations.Load(context.Background())
	// The sessions and repository workspace settings are the Volumes kind's
	// builtin (IMM-3151), seeded from the environment when it has none.
	startBuiltinVolumes(context.Background(), cfg, integrationKinds, d.installIntegrations, log)
	// The project links (IMM-2999) read the same registry.
	d.projectIntegrations = server.NewProjectIntegrationsAPI(pool, box, integrationKinds, log)
	// A person's own connections to them (IMM-3002), sealed with the same key.
	d.userIntegrations = server.NewUserIntegrationsAPI(pool, box, integrationKinds, log)
	// The built-in Huddle Mail MCP server (IMM-2754): listed at launch for a
	// project that opted in, and answered by the proxy itself through the
	// organization's email backend.
	huddleMail := server.NewHuddleMail(q, d.organizationEmail.SenderFor, fileReaderOf(folders, log), log)
	if err := d.sessionAPI.SetHuddleMail(huddleMail); err != nil {
		return fmt.Errorf("register Huddle Mail: %w", err)
	}
	// The built-in huddle_github server (IMM-3003): listed for a project whose
	// organization has the GitHub App installed and that has linked a
	// repository, and answered by the proxy itself through the App.
	if i, err := integrationKinds.Get(integrations.KindGitHub); err == nil {
		if gh, ok := i.(*github.GitHub); ok {
			if err := d.sessionAPI.SetHuddleGitHub(server.NewHuddleGitHub(q, gh, log)); err != nil {
				return fmt.Errorf("register huddle_github: %w", err)
			}
		}
	}
	d.sessionAPI.WithBuiltinMCPServers(d.mcpStore.EnabledNames)
	d.sessionAPI.WithInstructions(d.projectInstructions.LaunchInstructions)
	d.projectEgress = server.NewProjectEgressAPI(pool, targets, log)
	// Custom CIDR rules (IMM-2762) are off until the install names the
	// cluster's own ranges, which no such rule may open.
	cidrFloor, err := egress.NewCIDRFloor(splitList(cfg.KubeEgressFloorCIDRs))
	if err != nil {
		return fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS: %w", err)
	}
	d.projectEgress.WithCIDRFloor(cidrFloor)
	// The Admin's floor grants (IMM-2914) list the floor from discovery.
	if d.discovery != nil {
		d.projectEgress.WithFloorSource(d.discovery)
	}
	// A change reaches the project's running sessions (IMM-2771).
	d.projectEgress.WithEgressChanged(d.sessionAPI.EgressChanged)
	// Custom CIDR rules are built only while every node address lies inside
	// the floor, read from discovery; with discovery off they are not built.
	if d.discovery != nil {
		d.projectEgress.WithNodeIPs(d.discovery.NodeIPs)
	}
	d.sessionAPI.WithEgressLaunch(d.projectEgress.LaunchEgress)
	d.sessionAPI.WithInternetEgress(d.projectEgress.LaunchInternetEgress)
	// Kubernetes API subject (IMM-2763): only the Kubernetes driver makes
	// ServiceAccounts, and a project delete removes the project's.
	agentsNS := ""
	var kubeReader *server.KubeBindingReader
	if kd, ok := d.runtime.(interface {
		server.KubeAccessAccounts
		Namespace() string
	}); ok {
		agentsNS = kd.Namespace()
		d.projects.WithKubeAccounts(kd)
		d.sessionAPI.WithKubeNamespace(agentsNS)
		// The roles the account holds, for session.md (IMM-2963). The runtime
		// already built from the same client, so a failure here is only logged.
		if client, _, err := inCluster(); err != nil {
			log.Warn("session.md will say the project's roles could not be read", zap.Error(err))
		} else {
			kubeReader = server.NewKubeBindingReader(client)
			d.sessionAPI.WithKubeBindings(kubeReader.Bindings, cfg.KubeAPIServerEgress != "")
		}
	}
	d.projectKubeAccess = server.NewProjectKubeAccessAPI(agentsNS, cfg.KubeAPIServerEgress != "")
	// The Kubernetes tab (IMM-2964) reads the same cached bindings; without a
	// reader it says the roles could not be read.
	var grants func(context.Context, string, string) ([]server.KubeGrant, error)
	if kubeReader != nil {
		grants = kubeReader.Grants
	}
	d.projectKubeAccess.WithGrants(sqlc.New(pool), grants)
	// The harness image catalog and each project's images (IMM-2482): the
	// stock image is the deploy's HUDDLE_LAB_CLAUDE_IMAGE; catalog images
	// are off while HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX is unset.
	if cfg.KubeImagePrefix != "" {
		if err := runtime.CheckImagePrefix(cfg.KubeImagePrefix); err != nil {
			return fmt.Errorf("HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX: %w", err)
		}
	}
	d.images = server.NewHarnessImageAPI(pool, cfg.LabClaudeImage, cfg.KubeImagePrefix, cfg.KubeImageRegistryScheme, log)
	// The catalog images this deploy resolved, one per type huddle-containers
	// builds (IMM-3053, IMM-3091).
	// A bad entry is logged and dropped, never fatal.
	typeImages, problems := settings.ParseTypeImages(cfg.KubeTypeImages)
	for _, p := range problems {
		log.Warn("type image entry dropped", zap.String("setting", "HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES"), zap.String("problem", p))
	}
	// IMM-3109, release 1 of retiring the image type: a typed entry's stored
	// reference takes the digest this deploy built for its type, once, and
	// the type is cleared. Launches read the stored reference only.
	d.images.CarryOverTypeImages(ctx, typeImages)
	// A create runs the image it chose or the project's default, stored on
	// the session for every resume (IMM-2483).
	d.sessionAPI.WithImages(d.images.LaunchImage, d.images.InCatalog, d.images.StockReference())
	d.sessionAPI.WithImageResources(d.images.ImageResources)
	// IMM-3087, IMM-3112: every catalog image but the stock one gets the harness
	// injected from this image.
	d.sessionAPI.WithHarnessInjection(server.NewHarnessInjector(pool, cfg.KubeHarnessCLIImage))
	// A profile's and a step's pod resources are held to the global Admin's
	// ceiling at save and at every launch (IMM-3094).
	d.resourceCeiling = server.NewResourceCeilingAPI(pool, log).WithImageResources(d.images.ImageResources)
	d.sessionAPI.WithResourceCeiling(d.resourceCeiling.Ceiling)
	d.profiles.WithResourceBounds(d.resourceCeiling.Bounds)
	d.workflowSteps.WithResourceBounds(d.resourceCeiling.Bounds)
	// The Claude subscription login relay (IMM-2961), over the subscription
	// registry (IMM-2956).
	d.claudeLogin = server.NewClaudeLoginAPI(server.ClaudeSubscriptionLogins{A: d.subscriptions}, cfg.LabClaudeImage, log)
	d.userSettings = server.NewUserSettingsAPI(pool, log)
	d.users = server.NewUserAPI(q, authz, authz, log)
	// The set is read once before the server listens, so a blocked user is
	// refused from the first request; runBackground keeps it fresh.
	d.blocked = server.NewBlockedUsers(q, log)
	if err := d.blocked.Refresh(ctx); err != nil {
		return fmt.Errorf("read the blocked users: %w", err)
	}
	d.adminUsers = server.NewAdminUserAPI(q, authz, d.blocked, log)
	d.directory = server.NewDirectoryAPI(q, log)
	d.adminUsers.WithListingWake(d.sessionAPI.WakeListings)
	if vols != nil {
		d.projects.WithVolumes(vols)
		d.organizations.WithVolumes(vols)
		// Delete removes the project's extra claims, active and kept (IMM-3030).
		if ev, ok := vols.(server.ProjectExtraVolumes); ok {
			d.projects.WithExtraVolumes(ev)
			d.organizations.WithExtraVolumes(ev)
		}
	}
	d.integrationOutbox = q
	d.backfill = &personalBackfill{enabled: cfg.PersonalOrgBackfill, runner: d.organizations, jobs: db.Backfills{Pool: pool}, log: log}
	if folders != nil {
		d.projects.WithFiles(folders)
	}
	d.projectFiles, d.filesWrite = filesAPIs(folders, log)
	d.projects.WithRuns(d.sessionAPI)
	w.gate = server.NewSignInGate(authz, log).
		WithSignup(cfg.Signup).
		WithBootstrap(db.Bootstrap{Pool: pool, Enforcer: e}).
		WithInvitations(server.Invitations{Store: q, Bindings: authz, Log: log}).
		WithUsers(q).
		WithBlocked(q)
	return nil
}

// mustMCPOAuth is the OAuth handlers for the openapi command, where nothing
// is dialled and no store is read; building them cannot fail on these inputs.
func mustMCPOAuth() *server.MCPOAuthAPI {
	a, err := server.NewPGMCPOAuthAPI(nil, nil, nil, nil, "", nil)
	if err != nil {
		panic(err)
	}
	return a
}

// newAuthorizer is the production authorizer. Personal must be the
// organization store: without it the invite-only gate refuses everyone
// (IMM-2735), and a no-op finder would let personal bindings count.
func newAuthorizer(e *db.Enforcer, q *sqlc.Queries, pool *pgxpool.Pool) server.CasbinAuthorizer {
	return server.CasbinAuthorizer{Enforcer: e, Personal: db.OrganizationStore{Queries: q, Pool: pool}}
}

// invitationMailer builds the invitation email sender from the settings
// (IMM-2690). Without the whole configuration (the public address and the SES
// region, key id and secret) it returns the zero mailer, so invitations are
// made with the status not_configured; a configuration that is partial or that
// SES's client refuses is warned about and treated the same, so a pod whose
// optional Secret is half there still starts.
func invitationMailer(cfg settings.Config, log *zap.Logger) server.InvitationMailer {
	if cfg.SESRegion == "" && cfg.SESAccessKeyID == "" && cfg.SESSecretAccessKey == "" {
		log.Info("invitation emails are off: no Amazon SES credential is set")
		return server.InvitationMailer{}
	}
	if cfg.PublicURL == "" {
		log.Warn("invitation emails are off: HUDDLE_PUBLIC_URL is not set, so the email has no sign-in link")
		return server.InvitationMailer{}
	}
	sender, err := huddlemail.New(huddlemail.Config{Kind: huddlemail.KindSES, SES: huddlemail.SESConfig{
		Region: cfg.SESRegion, AccessKeyID: cfg.SESAccessKeyID, SecretAccessKey: cfg.SESSecretAccessKey,
	}})
	if err != nil {
		log.Warn("invitation emails are off: the Amazon SES settings are incomplete or wrong", zap.String("error", huddlemail.Redact(err, cfg.SESAccessKeyID, cfg.SESSecretAccessKey)))
		return server.InvitationMailer{}
	}
	log.Info("invitation emails are on", zap.String("from", cfg.InviteEmailFrom), zap.String("region", cfg.SESRegion))
	return server.InvitationMailer{Sender: sender, From: cfg.InviteEmailFrom, PublicURL: cfg.PublicURL, Secrets: []string{cfg.SESAccessKeyID, cfg.SESSecretAccessKey}}
}

// newIntegrationKinds builds the registry of compiled-in integrations exactly
// as the api uses it. Registering a kind compiles its level schemas, and
// CheckRequires then proves every requirement names a registered kind without a
// cycle; both fail here, at startup, and a test calls this same function
// (TestIntegrationKindsRegistry) so a bad registration fails CI rather than
// crash-looping the api. A story that adds an integration registers it here.
func newIntegrationKinds(kinds ...integrations.Integration) (*integrations.Registry, error) {
	reg := integrations.NewRegistry()
	if err := reg.Register(github.New()); err != nil {
		return nil, fmt.Errorf("register the GitHub integration: %w", err)
	}
	for _, k := range kinds {
		if err := reg.Register(k); err != nil {
			return nil, err
		}
	}
	if err := reg.CheckRequires(); err != nil {
		return nil, err
	}
	return reg, nil
}
