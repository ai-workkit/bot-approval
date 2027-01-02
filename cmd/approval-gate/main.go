// approval-gate는 제안 접수와 승인 버튼 전달을 HTTP로 받아 게이트를 돌리고, 승인 수가 찬 제안의
// 승인 문서를 폴더에 쓴다. 설정은 APPROVAL_ 환경 변수로 받는다(README.md).
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/approval/pgstore"
	"github.com/ai-workkit/bot-approval/approval/sqlitestore"
	"github.com/ai-workkit/bot-approval/botrecord"
	"github.com/ai-workkit/bot-approval/defs"
	"github.com/ai-workkit/bot-approval/internal/proposalapi"
	"github.com/ai-workkit/bot-approval/internal/service"
	"github.com/ai-workkit/bot-approval/signature"
	"github.com/ai-workkit/bot-record/otelrecord"
)

// version은 -ldflags "-X main.version=<값>"으로 넣는다.
var version = "dev"

const (
	exitFailure = 1
	exitConfig  = 2

	shutdownTimeout = 15 * time.Second
	flushTimeout    = 5 * time.Second
)

// configError는 설정을 고쳐야 하는 오류다. 종료 코드 2.
type configError struct{ error }

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	command := run
	if len(os.Args) > 1 {
		command = prepareOutbox
	}
	err := command(ctx, log)
	stop()
	if err == nil {
		return
	}
	log.Error("approval-gate 종료", "err", err.Error())
	if _, ok := errors.AsType[configError](err); ok {
		os.Exit(exitConfig)
	}
	os.Exit(exitFailure)
}

// prepareOutbox는 승인 문서 폴더를 소유자 전용으로 만든다. 볼륨의 폴더는 다른 사용자 권한이 있을 수 있어
// 차트가 그 아래 폴더를 이 명령으로 만든다. 있는 폴더의 권한은 바꾸지 않고 시작할 때 검사한다.
func prepareOutbox(context.Context, *slog.Logger) error {
	dir := os.Getenv("APPROVAL_OUTBOX_DIR")
	if len(os.Args) != 2 || os.Args[1] != "prepare-outbox" || dir == "" {
		return configError{errors.New("사용: APPROVAL_OUTBOX_DIR=<폴더> approval-gate [prepare-outbox]")}
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

// stateStore는 승인 상태와, 켰을 때 게시기가 읽어 갈 승인 문서를 함께 두는 저장소다.
type stateStore interface {
	approval.StateStore
	approval.EnvelopeStore
	// PrepareRejectReasons는 거절 이유를 적을 수 있는지 본다. 클릭이 온 뒤에 알면 거절까지 실패한다.
	PrepareRejectReasons(ctx context.Context) error
}

func openStore(ctx context.Context, cfg service.Config, dsn string) (stateStore, func() error, error) {
	if cfg.Store == service.StorePostgres {
		s, err := pgstore.Open(ctx, dsn)
		if err != nil {
			return nil, nil, err
		}
		return s, func() error { s.Close(); return nil }, nil
	}
	s, err := sqlitestore.Open(cfg.SQLitePath)
	if err != nil {
		return nil, nil, err
	}
	return s, s.Close, nil
}

// run은 설정, 설정 파일, 비밀값, 서명자, 저장소, 승인 문서 폴더, 기록기 순으로 만들고 마지막에 포트를 연다.
func run(ctx context.Context, log *slog.Logger) (err error) {
	version := version
	if version == "" {
		version = "dev"
	}
	cfg, err := service.LoadConfig()
	if err != nil {
		return configError{err}
	}
	files, err := service.LoadFiles(defs.ActionsJSON, cfg.RulesFile, cfg.UsersFile, cfg.OwnersFile)
	if err != nil {
		return configError{err}
	}
	secrets, err := cfg.LoadSecrets()
	if err != nil {
		return configError{err}
	}
	source, err := proposalapi.New(proposalapi.Config{
		BaseURL: cfg.ProposalAPIURL, Key: secrets.ProposalAPIKey, Roots: cfg.ProposalAPIRoots,
	})
	if err != nil {
		return configError{err}
	}
	signer, err := signature.New(signature.Config{
		KeyID: cfg.KeyID, Seed: secrets.Seed, MaxTTL: cfg.MaxTTL,
		Action: files.OrderParams(source.Detail), Actions: files.Actions,
	})
	if err != nil {
		return configError{err}
	}

	states, closeStore, err := openStore(ctx, cfg, secrets.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeStore()) }()
	var envelopes approval.EnvelopeStore
	if cfg.EnvelopeAPI {
		if err := states.PrepareEnvelopes(ctx); err != nil {
			return err
		}
		envelopes = states
	}
	if cfg.RejectReasons {
		if err := states.PrepareRejectReasons(ctx); err != nil {
			return err
		}
	}
	delivery, err := service.NewDirDelivery(cfg.OutboxDir)
	if err != nil {
		return err
	}

	provider, err := otelrecord.NewProvider(ctx, otelrecord.ExportConfig{
		EndpointURL: cfg.OTLPTracesURL, ServiceName: "bot-approval", ServiceVersion: version,
	})
	if err != nil {
		return configError{err}
	}
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { log.Error("OTel 오류", "err", err.Error()) }))
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), flushTimeout)
		defer cancel()
		err = errors.Join(err, provider.Shutdown(flushCtx))
	}()
	recorder, err := botrecord.New(botrecord.Config{
		Tracer: provider.Tracer("bot-approval"), Version: version,
		Errors: func(err error) { log.Error("기록 실패", "err", err.Error()) },
	})
	if err != nil {
		return err
	}

	var evidence service.EvidenceSource
	if cfg.ShowEvidence {
		evidence = source
	}
	sender := service.NewDecisionSender(states, source, log)
	handler, err := service.New(service.Deps{
		States: states, Source: source, Issues: source, Roles: source, Sign: source, Policy: service.NewPolicyChecker(source, files), Signer: signer, Files: files, Recorder: recorder,
		AppID: cfg.SlackAppID, CallerKeys: secrets.CallerKeys, Delivery: delivery, Envelopes: envelopes, Evidence: evidence, Reasons: cfg.RejectReasons, Log: log, Decided: sender.Wake,
	})
	if err != nil {
		return configError{err}
	}
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	// 뒤에서 도는 일은 저장소를 닫기 전에 멈춘다. 남은 일은 다음 시작이 이어서 한다.
	background, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	defer func() { stop(); running.Wait() }()
	if cfg.EnvelopeAPI {
		running.Go(func() { service.SweepEnvelopes(background, states, log) })
	}
	if cfg.SendDecisions {
		running.Go(func() { sender.Run(background) })
	} else {
		log.Warn("결정을 온톨로지에 보내지 않음. DB에 남고, 켜면 밀린 것부터 보냄", "key", "APPROVAL_SEND_DECISIONS")
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelError),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()
	log.Info("listening", "addr", listener.Addr().String(), "version", version,
		"store", cfg.Store, "key_id", signer.KeyID(), "public_key", signer.PublicKey())

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
