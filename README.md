# dbx

**企业级 Go 数据库接入底座** —— 统一配置加载、连接池治理、读写分离集群与全链路可观测；返回 100% 原生 `*gorm.DB`，不包装 ORM。

## 核心特性

- **统一配置层**：8 种数据库方言的 YAML / JSON / TOML 加载（按扩展名识别、按驱动名或首个非空段自动分派），默认值填充与 Fail-Fast 校验；亦支持 configx 配置中心（`xmiddleware.sqlx` 契约）。
- **五种建连入口**：结构体直传 `dbsql.Open`、配置文件 `dbsql.OpenPath`、读写分离 `dbsql.OpenCluster(Path)`、configx 配置中心 `dbsql.OpenFromConfigx` / 统一三件套 `dbsql.ReadAndCreate`。
- **读写分离集群**：基于 `dbresolver`，`sources` 写、`replicas` 读，`round_robin` / `random` 负载均衡。
- **调用链注入**：`orm.Open` 为 create / query / update / delete 四组回调注册 OTel span（`db.<operation>`，`db.operation` / `db.system` / `db.sql.table` / `db.query.text` 属性），无 Provider 时 no-op 零成本。
- **三路 Exporter**：jaeger（OTLP/HTTP）/ kafka（经 mqx kafkax）/ redis_stream（mqx POS/POC），按 `kafka > redis > jaeger` 优先级分发。
- **logx GORM Logger**：慢查询（`slow_threshold`）warn 降级，执行语句入日志（`db.statement` / `db.elapsed` / `db.rows`），ctx 带 span 时自动与调用链关联。
- **hubx 注册 provider**：`dbx.mysql` / `dbx.postgres` / `dbx.sqlite` / `dbx.tidb`，实现 `hubx.ClientProvider`，运行时按实例名批量构建 client。

## 支持的数据库

| 数据库 | config 类型 | GORM Dialector | 读写分离 | hubx provider |
|---|---|---|---|---|
| MySQL | `*config.MySQLConfig` | `mysql` | ✅ | `hubx/mysqlx`（`dbx.mysql`） |
| PostgreSQL | `*config.PostgresConfig` | `postgres` | ✅ | `hubx/postgresx`（`dbx.postgres`） |
| SQLite | `*config.SQLiteConfig` | `sqlite` | n/a | `hubx/sqlitex`（`dbx.sqlite`） |
| TiDB | `*config.TiDBConfig` | `mysql`（线协议兼容） | ✅ | `hubx/tidbx`（`dbx.tidb`） |
| MariaDB | `*config.MariaDBConfig` | `mysql`（线协议兼容） | ✅ | — |
| GaussDB | `*config.GaussDBConfig` | `postgres`（线协议兼容） | ✅ | — |
| MSSQL | `*config.MSSQLConfig` | `sqlserver` | ✅ | — |
| Oracle | `*config.OracleConfig` | ❌ `orm.Dialector` 返回明确错误 | ❌ | — |

ORM 层仅实现 gorm（`orm.Open` / `orm.OpenNoTrace`）；xorm / sqlx 契约保留未实现。默认端口：MySQL/TiDB/MariaDB 3306、PostgreSQL/GaussDB 5432、MSSQL 1433。

## 快速开始

```bash
go get github.com/gospacex/dbx
```

结构体直传（返回原生 `*gorm.DB`，事务 / `Preload` / `Scopes` / Hooks 全部保留）：

```go
import (
	"github.com/gospacex/dbx/config"
	"github.com/gospacex/dbx/dbsql"
)

db, err := dbsql.Open(&config.MySQLConfig{
	BaseDBConfig: config.BaseDBConfig{
		CommonNetworkConfig: config.CommonNetworkConfig{
			Host: "127.0.0.1", Port: 3306,
			Username: "app", Password: "secret", Database: "orders",
		},
		Pool: &config.PoolConfig{MaxOpenConns: 50, MaxIdleConns: 10, ConnMaxLifetime: 1800},
	},
})
if err != nil {
	log.Fatal(err)
}

var users []User
db.Where("name = ?", "alice").Find(&users)
```

configx 配置中心（生产推荐，支持热线更新）：

```go
db, err := dbsql.ReadAndCreate(configx.ConfigOptions{ConfigFile: "config.yaml"})
defer dbsql.ShutdownTracerProvider(ctx) // 若 enable_trace: true，进程退出前冲刷 span
```

## 配置参考

```yaml
mysql:
  host: 127.0.0.1
  port: 3306
  username: app
  password: secret
  database: orders
  pool:                    # 必须嵌套在驱动段内
    max_open_conns: 50
    max_idle_conns: 10
    conn_max_lifetime: 1800   # 秒（文件路径语义；configx 路径为 duration 字符串，0 = 不限制）
    conn_max_idle_time: 600
tracing:                  # 必须是顶层段，键名是 tracing 不是 trace
  enabled: true
  service: order-service
  exporter: jaeger        # jaeger | kafka | redis_stream
  endpoint: localhost:4318
  sampler_type: parentbased_always_on
  sampler_ratio: 1.0
```

| 字段 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `host` / `port` / `username` / `password` / `database` | — | — | 连接要素（必填） |
| `pool.max_open_conns` / `max_idle_conns` | int | 50 / 10 | `<=0` 取默认；idle 自动封顶 open |
| `pool.conn_max_lifetime` / `conn_max_idle_time` | int（秒） | 1800 / 600 | 文件路径语义 |
| `tracing.enabled` | bool | `false` | 关闭时不初始化任何 TracerProvider |
| `tracing.exporter` | string | `jaeger` | `jaeger` / `kafka` / `redis_stream` |
| `tracing.endpoint` | string | 按 exporter | jaeger `localhost:4318`；kafka/redis 支持逗号分隔多节点 |
| `tracing.sampler_type` | string | `parentbased_always_on` | `parentbased_always_on` / `always_off` / `parentbased_traceidratio` 等 |
| `tracing.mode` | string | `single` | 仅 redis_stream：`single`（POS）/ `cluster`（POC） |
| `tracing.topic` / `stream` | string | `otel-traces` | kafka / redis 专有 |

configx 契约（`xmiddleware.sqlx.databases.<name>`）：`dsn`（必填）/ `dialect`（缺省从 DSN 推断）/ `max_open_conns` / `max_idle_conns` / `conn_max_lifetime`（duration）/ `slow_threshold` / `enable_log` / `log_level` / `enable_trace` / `tracing.*` 子段（优先于 `enable_trace`）。完整对齐证明见 `dbsql/configx_test.go`（直接读取 configx 契约文件逐字段断言）。

## 高级主题

- **集群**：`sources` 至少 1 个、`replicas` 可空、`load_balance` 非法值直接报错；写走 master、读走 replica（round_robin）。
- **可观测性**：`dbsql.ShutdownTracerProvider(ctx)` 幂等、关闭顺序固定（先 flush 追踪再关连接池）；kafka Shutdown 时 10s 超时 Flush 防丢 span。自建 TracerProvider 时勿同时开启 `tracing.enabled`（dbx 会覆盖全局 Provider）。
- **已知约束**：本模块依赖 configx / logx / hubx 三个未发布兄弟模块（本地 replace），`replace` **不向下传递**，消费方须在自己 `go.mod` 重复声明；不要把 mqx replace 到兄弟目录（包名布局不同会断裂导入图）。

## 测试

```bash
# 单元测试（含 -race）
go test -count=1 -race ./config/... ./dbsql/... ./orm/... ./observability/...

# e2e（需 docker：MySQL / Postgres / Redis / Kafka / Jaeger）
go test -tags e2e -count=1 -timeout 300s ./e2e/...
```

e2e 端点全部可用 `DBX_E2E_*` 环境变量覆盖（`DBX_E2E_MYSQL_HOST` / `_PORT` / `_USER` / `_PASS` / `_DB`、`DBX_E2E_PG_*`、`DBX_E2E_REDIS_ADDR`、`DBX_E2E_KAFKA_BROKER`、`DBX_E2E_JAEGER_OTLP` 等），端口映射变化时无需改测试代码。示例：`examples/mysql-crud`（4 入口 × CRUD × 3 路 exporter）、`examples/sqlite-configx`（configx 全契约键，无外部依赖）。

## 许可证

MIT License — 详见 [LICENSE](LICENSE)。
