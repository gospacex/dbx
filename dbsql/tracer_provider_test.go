package dbsql

import (
	"context"
	"testing"

	"github.com/gospacex/dbx/config"
	"github.com/gospacex/traceflag"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// saveTracerGlobalsForTest 保存 #9 相关的全部进程级现场（OTel 全局
// provider/propagator、dbx 自身装配状态、traceflag 总闸），返回恢复函数。
// OTel 全局状态是进程单例且 delegateTraceOnce 只能前进，dbx 的
// globalTP/prevTP/prevProp 同样是包级全局；这些测试串行执行，但仍必须
// 在结束时完整还原，避免污染同包其余 trace 用例。
func saveTracerGlobalsForTest() func() {
	savedTP := otel.GetTracerProvider()
	savedProp := otel.GetTextMapPropagator()
	tpMu.Lock()
	savedGlobalTP, savedPrevTP, savedPrevProp := globalTP, prevTP, prevProp
	tpMu.Unlock()
	savedEnabled := traceflag.Enabled()

	return func() {
		tpMu.Lock()
		globalTP, prevTP, prevProp = savedGlobalTP, savedPrevTP, savedPrevProp
		tpMu.Unlock()
		otel.SetTracerProvider(savedTP)
		otel.SetTextMapPropagator(savedProp)
		traceflag.SetEnabled(savedEnabled)
		traceflag.UnsetComponent("dbx")
	}
}

// markerProp 是一个指针类型的 TextMapPropagator：指针可作 identity 比较，
// 每个实例互不相等，用作「装配前 / 宿主」现场标记，与 dbx 装配写入的
// propagation.TraceContext{} 明确区分。刻意不用
// propagation.NewCompositeTextMapPropagator —— 它底层含 slice，不可比较，
// 放进接口做 != 会 panic。
type markerProp struct{ tag string }

func (*markerProp) Inject(context.Context, propagation.TextMapCarrier) {}
func (*markerProp) Extract(ctx context.Context, _ propagation.TextMapCarrier) context.Context {
	return ctx
}
func (*markerProp) Fields() []string { return nil }

func distinctProp() propagation.TextMapPropagator { return &markerProp{tag: "marker"} }

// TestExtractTracingAndApply_KeepsHostSDKProvider 覆盖 #9 的早退分支：
// 宿主已通过 otel.SetTracerProvider 装配了真实 SDK provider 时，dbx 开启
// tracing 也不得覆盖它、不得改它的 propagator、不得装配自己的 provider，
// 且随后 ShutdownTracerProvider 必须是 no-op（绝不 shutdown 宿主 provider）。
// 该分支在 CreateExporter 之前返回，纯内存、不连接任何外部 exporter。
func TestExtractTracingAndApply_KeepsHostSDKProvider(t *testing.T) {
	restore := saveTracerGlobalsForTest()
	defer restore()

	ctx := context.Background()
	traceflag.SetEnabled(true) // 确保总闸放行，让 Apply 进入后续判定

	hostTP := sdktrace.NewTracerProvider()
	defer func() { _ = hostTP.Shutdown(ctx) }()
	hostProp := distinctProp()
	otel.SetTracerProvider(hostTP)
	otel.SetTextMapPropagator(hostProp)

	// 从「dbx 尚未装配」的干净状态开始。
	tpMu.Lock()
	globalTP, prevTP, prevProp = nil, nil, nil
	tpMu.Unlock()

	tc := &config.TracingConfig{Enabled: true}
	if err := ExtractTracingAndApply(ctx, tc); err != nil {
		t.Fatalf("ExtractTracingAndApply error: %v", err)
	}

	if got := otel.GetTracerProvider(); got != hostTP {
		t.Fatalf("host TracerProvider was replaced: got %T, want hostTP identity", got)
	}
	if got := otel.GetTextMapPropagator(); got != hostProp {
		t.Fatalf("host propagator was replaced: got %T, want hostProp identity", got)
	}
	tpMu.Lock()
	g := globalTP
	tpMu.Unlock()
	if g != nil {
		t.Fatal("dbx installed its own provider although host already had an SDK provider")
	}

	// Shutdown 必须是 no-op，尤其不能 shutdown 宿主的 provider。
	if err := ShutdownTracerProvider(ctx); err != nil {
		t.Fatalf("ShutdownTracerProvider error: %v", err)
	}
	if got := otel.GetTracerProvider(); got != hostTP {
		t.Fatalf("ShutdownTracerProvider displaced host provider: got %T, want hostTP identity", got)
	}
}

// TestShutdownTracerProvider_RestoresPreviousState 覆盖 #9 的恢复分支：
// dbx 自己装配过 provider 后，Shutdown 必须把全局 provider/propagator
// 还原成装配前的现场，并清空自身状态，避免退出后全局指向已 shutdown 的
// provider 而静默丢弃后续 span。用无 exporter 的纯内存 SDK provider，
// 其 Shutdown 不连网络。
func TestShutdownTracerProvider_RestoresPreviousState(t *testing.T) {
	restore := saveTracerGlobalsForTest()
	defer restore()

	ctx := context.Background()
	beforeTP := otel.GetTracerProvider() // 装配前现场
	beforeProp := distinctProp()

	dbxTP := sdktrace.NewTracerProvider() // 无 processor，Shutdown 立即返回
	dbxProp := propagation.TraceContext{}

	tpMu.Lock()
	globalTP, prevTP, prevProp = dbxTP, beforeTP, beforeProp
	tpMu.Unlock()
	otel.SetTracerProvider(dbxTP)
	otel.SetTextMapPropagator(dbxProp)

	if err := ShutdownTracerProvider(ctx); err != nil {
		t.Fatalf("ShutdownTracerProvider error: %v", err)
	}

	if got := otel.GetTracerProvider(); got != beforeTP {
		t.Fatalf("previous TracerProvider not restored: got %T, want beforeTP identity", got)
	}
	if got := otel.GetTextMapPropagator(); got != beforeProp {
		t.Fatalf("previous propagator not restored: got %T, want beforeProp identity", got)
	}
	tpMu.Lock()
	g, p, pp := globalTP, prevTP, prevProp
	tpMu.Unlock()
	if g != nil || p != nil || pp != nil {
		t.Fatalf("dbx tracer state not cleared: globalTP=%v prevTP=%v prevProp=%v", g, p, pp)
	}
}

// TestShutdownTracerProvider_DoesNotOverrideHostReregisteredProvider 覆盖
// #9 的守卫分支：若宿主在 dbx 之后又重新设置了自己的 provider，Shutdown
// 检测到当前全局已不是 dbx 的 provider，就不应把现场改回 prevTP（否则会
// 覆盖宿主的新设置），但仍要关掉并清理 dbx 自己那个 provider。
func TestShutdownTracerProvider_DoesNotOverrideHostReregisteredProvider(t *testing.T) {
	restore := saveTracerGlobalsForTest()
	defer restore()

	ctx := context.Background()
	dbxTP := sdktrace.NewTracerProvider()
	hostNewTP := sdktrace.NewTracerProvider()
	defer func() { _ = hostNewTP.Shutdown(ctx) }()

	tpMu.Lock()
	globalTP, prevTP, prevProp = dbxTP, otel.GetTracerProvider(), distinctProp()
	tpMu.Unlock()
	// 宿主在 dbx 装配之后重新设置了自己的 provider。
	otel.SetTracerProvider(hostNewTP)

	if err := ShutdownTracerProvider(ctx); err != nil {
		t.Fatalf("ShutdownTracerProvider error: %v", err)
	}

	if got := otel.GetTracerProvider(); got != hostNewTP {
		t.Fatalf("host reregistered provider was overwritten: got %T, want hostNewTP identity", got)
	}
	tpMu.Lock()
	g, p, pp := globalTP, prevTP, prevProp
	tpMu.Unlock()
	if g != nil || p != nil || pp != nil {
		t.Fatalf("dbx tracer state not cleared: globalTP=%v prevTP=%v prevProp=%v", g, p, pp)
	}
}
