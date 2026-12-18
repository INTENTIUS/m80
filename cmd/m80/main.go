// Command m80 runs the Lambda MicroVMs emulator.
//
// Point any AWS SDK at it with an endpoint override and it answers the
// service's wire protocol. Operations that are routed but not yet implemented
// answer 501, and /_m80/health reports exactly which those are.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/intentius/m80"
	"github.com/intentius/m80/internal/api"
	"github.com/intentius/m80/internal/clock"
	"github.com/intentius/m80/internal/connectors"
	"github.com/intentius/m80/internal/faults"
	"github.com/intentius/m80/internal/images"
	"github.com/intentius/m80/internal/inject"
	"github.com/intentius/m80/internal/limits"
	"github.com/intentius/m80/internal/managedimages"
	"github.com/intentius/m80/internal/store"
	"github.com/intentius/m80/internal/sts"
	"github.com/intentius/m80/internal/tags"
	"github.com/intentius/m80/internal/tokens"
	"github.com/intentius/m80/internal/vms"
)

func main() {
	addr := flag.String("addr", ":4290", "listen address")
	logLevel := flag.String("log-level", "info", "debug, info, warn or error")
	showVersion := flag.Bool("version", false, "print the version and exit")
	// One hop of a build state machine. Short enough that a conformance run
	// is quick, long enough that a demo shows the intermediate states rather
	// than jumping straight to CREATED.
	buildDelay := flag.Duration("build-delay", time.Second, "delay per build state transition")
	// The per-VM endpoint stands in for whatever the user's own image would
	// serve, so the payload has to be theirs. Empty means m80's default body,
	// which reports the state marker.
	stubBody := flag.String("vm-stub-body", "", "file whose contents the per-VM endpoint returns; empty for m80's default")
	// Off by default: with no mapping the endpoint answers with its stub.
	upstreams := tokens.Upstreams{}
	flag.Var(upstreams, "vm-upstream",
		"<image-name>[:<port>]=<host:port>: proxy that port of the endpoint of VMs run from that image there once the token and port checks pass; the port defaults to 8080, and an unmapped port gets 502; repeatable")
	// The service hands out https:// endpoints. Off by default: it is only
	// useful once something resolves the endpoint hostnames to this process,
	// which the UAT harness arranges and a plain `docker run` does not.
	vmTLSAddr := flag.String("vm-tls-addr", "",
		"also serve over HTTPS on this address, with a self-signed certificate for *.lambda-microvm.<region>.on.aws, so a VM endpoint is reachable as https://<endpoint>/ once its name resolves here; empty for off")
	// Quotas and throttles. The memory ceiling is recorded and on by default;
	// throttling was never observed live and is off unless asked for.
	maxMemory := flag.Int("max-account-memory-mib", limits.DefaultAccountMemoryMiB,
		"account allocated-memory ceiling across running VMs; 0 for uncapped")
	// AWS's quotas beyond the recorded ceiling, each off unless set: the
	// two per-architecture memory pools and the count quotas.
	maxArm := flag.Int("max-arm64-memory-mib", 0, "ARM_64 allocated-memory pool across running VMs; 0 for uncapped")
	maxX86 := flag.Int("max-x86-64-memory-mib", 0, "X86_64 allocated-memory pool across running VMs; 0 for uncapped")
	maxImages := flag.Int("max-images", 0, "cap on MicroVM images per Region; 0 for uncapped")
	maxVersions := flag.Int("max-image-versions", 0, "cap on versions per MicroVM image; 0 for uncapped")
	maxBuilds := flag.Int("max-concurrent-image-builds", 0,
		"cap on in-flight image builds, answered 402 ServiceQuotaExceededException; 0 for uncapped")
	maxConnectors := flag.Int("max-network-connectors", 0, "cap on network connectors per Region; 0 for uncapped")
	maxVMs := flag.Int("max-microvms", 0, "cap on non-terminal VMs; 0 for uncapped")
	maxSnapshots := flag.Int("max-concurrent-snapshot-creates", 0,
		"cap on in-flight image builds; 0 for uncapped")
	throttleEvery := flag.Int("throttle-requests-per-interval", 0,
		"requests allowed per interval before throttling; 0 disables throttling")
	throttleInterval := flag.Int("throttle-interval-seconds", 1, "length of the throttle interval")
	throttleReason := flag.String("throttle-reason", "",
		"ThrottleReason on throttles for the connector and tags families; the MicroVM model has no Reason member")
	opThrottles := flag.String("throttle-operations", "",
		"per-operation rate limits as Operation=N,..., N requests per -throttle-interval-seconds (so per second only at the default interval), e.g. RunMicrovm=5,SuspendMicrovm=2; an operation m80 does not serve is refused")
	awsThrottles := flag.Bool("throttle-aws-defaults", false,
		"apply AWS's documented default rate for each MicroVM operation (RunMicrovm 5, GetMicrovm 100, and so on), per -throttle-interval-seconds, so per second only at the default interval; -throttle-operations overrides single entries")
	retryAfter := flag.Int("throttle-retry-after-seconds", 0, "Retry-After on throttles; 0 omits it")
	// Failure injection is destructive by design and nothing under /_m80/ is
	// signed, so anything that can reach the port can arm a lever. Off unless
	// asked for, same posture as -serve-sts.
	enableInjection := flag.Bool("enable-injection", false,
		"expose the failure-injection levers at POST /_m80/inject, so a consumer pointed at the container can provoke a failed build, a connector failure code, InsufficientCapacityException on RunMicrovm or ConflictException on a token operation")
	serveSTS := flag.Bool("serve-sts", false,
		"answer sts:GetCallerIdentity, for consumers whose startup gate calls it before they will report ready; not an STS emulation, every other action gets 501")
	flag.Parse()

	if *showVersion {
		fmt.Println(m80.Version)
		return
	}

	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		fmt.Fprintf(os.Stderr, "bad -log-level %q\n", *logLevel)
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	st := store.New()
	clk := clock.Real{}
	srv := api.NewServer(clk, st, m80.Version)
	managedimages.Register(srv)
	if *throttleReason != "" && !limits.ValidThrottleReason(*throttleReason) {
		fmt.Fprintf(os.Stderr, "bad -throttle-reason %q; want one of %v\n", *throttleReason, limits.ThrottleReasons)
		os.Exit(2)
	}
	perOp, err := limits.ParseOperationRates(*opThrottles, *awsThrottles)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bad -throttle-operations: %v\n", err)
		os.Exit(2)
	}
	limitSvc := limits.NewService(clk, limits.Config{
		OperationRates:               perOp,
		RequestsPerInterval:          *throttleEvery,
		IntervalSeconds:              *throttleInterval,
		Reason:                       *throttleReason,
		RetryAfterSeconds:            *retryAfter,
		MaxAccountMemoryMiB:          *maxMemory,
		MaxConcurrentSnapshotCreates: *maxSnapshots,
		MaxMicrovms:                  *maxVMs,
		MaxArm64MemoryMiB:            *maxArm,
		MaxX8664MemoryMiB:            *maxX86,
		MaxImages:                    *maxImages,
		MaxImageVersions:             *maxVersions,
		MaxConcurrentBuilds:          *maxBuilds,
		MaxNetworkConnectors:         *maxConnectors,
	})
	faultSet := faults.New()
	srv.Gate = faults.Chain(faultSet.Gate, limitSvc.Gate)

	imageSvc := images.NewService(clk, st, *buildDelay)
	imageSvc.SnapshotQuota = limitSvc
	imageSvc.Quotas = limitSvc
	vmSvc := vms.NewService(clk, st, *buildDelay)
	// Each side asks the other one question: images refuses to delete while a
	// VM runs, and vms refuses to run an image with nothing built.
	images.Register(srv, imageSvc, vmSvc)
	vms.Log = log
	vms.Register(srv, vmSvc, imageSvc, limitSvc)

	var stub []byte
	if *stubBody != "" {
		raw, err := os.ReadFile(*stubBody)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bad -vm-stub-body: %v\n", err)
			os.Exit(2)
		}
		stub = raw
	}
	connectorSvc := connectors.NewService(clk, st, *buildDelay)
	connectors.Log = log
	connectorSvc.Quota = limitSvc
	connectors.Register(srv, connectorSvc)
	// A run names connectors that must exist, and a connector can say which
	// VMs still use it.
	vmSvc.Connectors = connectorSvc
	connectorSvc.Users = vmSvc
	tags.Register(srv, imageSvc, vmSvc, connectorSvc)
	if *enableInjection {
		inject.Register(srv, &inject.Service{Images: imageSvc, Connectors: connectorSvc, Faults: faultSet})
		log.Warn("failure injection enabled", "path", inject.Path)
	} else {
		inject.RegisterDisabled(srv)
	}
	tokenSvc := tokens.NewService(clk)
	tokens.Register(srv, tokenSvc, vmSvc)
	// A VM's endpoint is a different host answered by the same process, so it
	// cannot be a route pattern; it gets first look at every request instead.
	ep := tokens.NewEndpoint(tokenSvc, vmSvc, stub)
	if len(upstreams) > 0 {
		ep.SetUpstreams(upstreams, func(region, id string) (string, bool) {
			vm, ok := vmSvc.Get(region, id)
			if !ok {
				return "", false
			}
			// ImageArn is fixed at run, so it is safe to read unlocked.
			_, name, ok := strings.Cut(vm.ImageArn, ":microvm-image:")
			return name, ok
		})
		log.Info("proxying VM endpoints", "upstreams", upstreams.String())
	}
	endpoint := ep.Intercept
	srv.Intercept = endpoint
	if *serveSTS {
		// STS is AWS Query rather than rest-json: a POST to / with a
		// form-encoded body, which the route table cannot express. It shares
		// the endpoint's pre-route hook, and is asked second so a VM endpoint
		// on / still wins.
		stsHandler := &sts.Handler{}
		srv.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
			if endpoint(w, r) {
				return true
			}
			if sts.Claims(r) {
				stsHandler.ServeHTTP(w, r)
				return true
			}
			return false
		}
		log.Info("serving sts:GetCallerIdentity",
			"why", "a consumer startup gate needs it; this is a shim, not an STS emulation")
	}

	impl := len(srv.Implemented())
	log.Info("m80 starting",
		"version", m80.Version,
		"addr", *addr,
		"operations", fmt.Sprintf("%d/%d implemented", impl, len(api.Routes)))

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Shut down on a signal rather than dying mid-response, so a container
	// restart does not look like a service fault to whatever is polling it.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 2)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	var tlsSrv *http.Server
	if *vmTLSAddr != "" {
		cfg, err := tokens.TLSConfig()
		if err != nil {
			fmt.Fprintf(os.Stderr, "-vm-tls-addr: %v\n", err)
			os.Exit(1)
		}
		tlsSrv = &http.Server{
			Addr:              *vmTLSAddr,
			Handler:           srv,
			TLSConfig:         cfg,
			ReadHeaderTimeout: 10 * time.Second,
		}
		go func() {
			if err := tlsSrv.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
		log.Info("serving VM endpoints over HTTPS", "addr", *vmTLSAddr, "certificate", "self-signed")
	}

	select {
	case err := <-errc:
		log.Error("listen failed", "error", err)
		os.Exit(1)
	case <-ctx.Done():
		log.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if tlsSrv != nil {
		if err := tlsSrv.Shutdown(shutdownCtx); err != nil {
			log.Error("shutdown", "error", err)
		}
	}
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Error("shutdown", "error", err)
		os.Exit(1)
	}
}
