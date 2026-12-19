# Changelog

本文件是唯一的发布说明来源。GitHub Release 的正文由 `.github/workflows/release.yml`
从对应 tag 的段落抽取（`body_path`），**不使用 commit message**。

写入约定：

- 每个版本一段，标题必须是 `## <tag> — <日期>`，tag 与推送的 git tag **完全一致**。
- 段落从 `## ` 开始，到下一个 `## ` 或文件结尾为止。
- 推送 tag 前先在本地跑一遍抽取，确认非空且命中目标版本。

## v1.0.11 — 2026-12-19

### Added

- **账号语法 `ip-<出口IP>` 钉住出口**：把账号写成 `ip-<IPv4>`（如 `KR-OC.ip-116.38.204.174`）就是
  「固定走这个出口 IP」，代理用户名直接生效，不用先调 `PUT /leases`：resin 在该平台可路由视图里找
  `egress_ip == 该地址` 的节点、建好粘性租约，之后一直固定在这个 IP（同 IP 多节点时取延迟更优者）。
  IPv6 用无冒号写法 `ip6-<32 位十六进制>`（Basic 认证的用户名按 `:` 切分，不能写 `ip-2001:db8::1`）。
  - **绝不静默回退**：格式非法 → `INVALID_ACCOUNT`（400）；该 IP 没有可路由节点（不存在 / 被拉黑 /
    被 `latency_top_n` 切掉）→ `PINNED_IP_UNAVAILABLE`（503）。被钉租约失效重建、以及连接阶段换路
    （failover）时都只在同一 IP 的节点里找，找不到报错，不会换 IP。
  - 非 `ip-`/`ip6-` 前缀的账号（含 `rehab-<ip>`）行为不变。
  - 说明见 `DESIGN.md` 的 Account 语法与错误码表。

## v1.0.10 — 2026-12-19

### Added

- **按节点钉租约的接口**：`PUT /api/v1/platforms/{id}/leases/{account}`，body `{"node_hash":"…"}`。
  把该账号的粘性租约固定到指定节点（没有租约就新建），供外部（供应商插件）用这个出口
  发一次测试请求。节点必须在该平台的可路由视图里——被拉黑的 IP 要先解黑。
  实现在 `ControlPlaneService.PinLease`（复用 `Router.UpsertLease`），响应同 GET lease。

## v1.0.9 — 2026-12-18

### Fixed

- **高级配置里没有「开启探测」开关，导致平台永远不探测**：后端探测仍要求 `probe_enabled=true`，
  而该字段的界面开关在 v1.0.3 被移除，`POST/PATCH` 也不再到前端发送它 —— 于是 KR-OC / KR-HOST-OC
  这类「高级配置开、URL 也填了」的平台 `probe_enabled=false`，`sweepAll` 永远跳过，IP 列表整列「未测」。
  现在把开关加回「探测配置」区块（`开启探测`，绑定 `probe_enabled`），保存时随 PATCH 提交；
  探测条件仍为 `advanced_enabled && probe_enabled && probe_url 非空`，URL 留空同样不探测。
  启动告警文案也改为「探测关闭（probe_enabled 或 probe_url）」并只在高级开启且实际不会探测时告警。

## v1.0.8 — 2026-12-18

### Fixed

- **手动拉黑不会立即从可路由视图剔除**：`SetPlatformEgressBlacklist` 只清了该 IP 的租约
  （`EvictLeasesForIP`），没有重建平台的可路由视图——可路由视图是在节点判决/订阅刷新/保存平台时
  才重建的，所以拉黑后新连接仍可能落到该 IP，直到下一次刷新。现在手动拉黑/解黑后立即调用
  `RebuildPlatform`，新连接马上走别的出口；解黑也立即恢复。
  （自动判决路径不受影响：`PlatformProbe` 的 `OnVerdictChange` 本来就会重建。）

## v1.0.7 — 2026-12-18

### Changed

- **启用 ip-api 的 `proxy` 标志，但加消费级 ISP 否决**：`proxy=true` 只有在 ASN 关键字没有把该 IP
  判成消费级 ISP 时才算 hosting。实测被 ip-api 标 proxy 的家宽（Korea Telecom 58、Sony 13、
  LG POWERCOMM 7、SK Broadband 5、KDDI 5、SoftBank 3…）全部由 ASN 关键字挡回 `residential`；
  被标 proxy 的 hosting 全是 IDC（GTHost、Datacamp、SoftEther、Greenhost、GSL、Alibaba、Oracle…）。
  效果：41 个 `unknown`（有出口 IP）转成 `hosting`，0 个 residential/mobile 被误改。
- **补消费级 ISP 关键字**：rostelecom / vodafone / aknet / time dotcom / splius / wi-net / optage /
  internet initiative japan / hkt limited / editnet / 2connect / wicam / ntt pc / global sarana。

## v1.0.6 — 2026-12-18

### Changed

- **IP 类型判定顺序改为 离线库 → ip-api → ASN 关键词**：上一版把 ASN 关键字放在 ip-api 之前，
  现按确认的顺序调整。每一级只在有正面信号时才给出结论，都判不出仍然是 `unknown`（绝不猜 residential）。

## v1.0.5 — 2026-12-18

### Added

- **ip-api.com 作为 IP 类型的补充信号**：新增 `geoip.IPAPIService`（批量接口，每批 100 个、2 秒间隔，
  本地 JSON 缓存 7 天过期，每 5 分钟后台补查缺失 IP，分类路径只读缓存不发网络请求）。
  只采用它的 `hosting` / `mobile` 标志：**`proxy` 标志绝不使用**——VPN Gate 落地在普通 ISP 上，
  ip-api 会把 Korea Telecom、LG POWERCOMM、SoftBank 这类住宅宽带标成 proxy=true。
  优先级：离线库 anonymizer 标记 → ASN 关键字（住宅/移动/机房）→ ip-api hosting/mobile → `unknown`。
  实测同批 186 个出口 IP：两者一致 150，离线库多判出 43 个机房（Datacamp/GTHost/Greenhost/GSL 等），
  ip-api 多判出 7 个（其中 SoftBank 是误报，被 ASN 关键字挡下）。

### Fixed

- **`residential` 桶混入大量机房/VPN**：之前「离线库没标记」就一律当 residential，而离线库覆盖不到的
  VPN 运营商（如 SoftEther / VPN Gate 的 AS36599）和中小 IDC ASN 全被归成住宅。
  现在只有**正面证据**才算 residential：离线库的 `is_residential_proxy`，或 ASN org 关键字命中消费级 ISP；
  其余落到 `unknown`。同时清掉 `telecom` 这种会命中 `Telecommunication` 的过宽关键字（改为具体的
  `china telecom` / `deutsche telekom` / `telecom italia` 等），`colo` 会命中 `Colombia` 也改成 `colocation`。
  新增 hosting 关键字：softether / vpngate / mullvad / nordvpn / expressvpn / path network / g-core。
  后果：`residential` 从 598 降到约 260，`hosting` 1515→约 1660，`unknown` 345→约 520；
  想「排除机房」用 `!hosting`（含 unknown），想「只要住宅」用 `residential`。

## v1.0.4 — 2026-12-18

### Changed

- **IP 类型筛选划入基础配置**：`ip_type_filters` 不再属于高级配置，关闭 `advanced_enabled` 后依然生效，
  与 `region_filters` 同级，可直接用它创建「某国家宽 / 某国机房」平台，不再受总开关牵连。
  - 后端：`MatchesBaseConfig` 纳入 IP 类型判定；高级配置关闭时仍校验 `ip_type_filters`（其余高级参数校验跳过）。
  - 前端：IP 类型选择移到「配置」页的基础表单（新建平台表单同样可选），高级页不再重复提供；
    高级页保存不再覆盖 `ip_type_filters`。

## v1.0.3 — 2026-12-18

### Added

- **IP 类型改用 open-anonymous-ip 离线库判定**：新增 `geoip.AnonymousService`，读取
  MaxMind 兼容格式的 `open-anonymous-ip.mmdb`（`is_hosting_provider` / `is_anonymous_vpn` /
  `is_public_proxy` / `is_tor_exit_node` → `hosting`；未标记 IP 与 `is_residential_proxy` → `residential`），
  随 GeoIP 定时任务每日下载更新并做 SHA256 校验；ASN org 关键词作为回退并继续负责 `mobile`。
  平台 `ip_type_filters`、节点列表、平台 IP 列表统一走同一解析器。
- **resin-next 自有代理源可按 IP 类型筛选**：平台可用 `region_filters` + `ip_type_filters`
  组合出“某国家宽 / 某国机房”，不再依赖上游订阅 tag。
- 资源页新增「IP 类型库状态」卡片与手动更新（`target=ip_type`）。

### Fixed

- **高级配置关闭后探测仍在跑**：平台探测循环原先只看 `probe_enabled` 与 `probe_url`，未检查
  `advanced_enabled`。现在 `!advanced_enabled || !probe_enabled || URL 为空` 一律跳过；
  连接阶段换路（failover）同样受总开关约束。
- **高级配置开关保存不了**：前端保存 PATCH 漏提交 `advanced_enabled`，导致界面关闭后数据库仍为开。
- 关闭高级配置时不再校验探测 URL / 判决 / 换路参数（清空 URL 表示不探测），手动拉黑接口明确报错；
  启动时重新挂载 BlacklistLookup / ASNLookup / IPTypeLookup 并重建平台视图。

## v1.0.2 — 2026-10-27

### Fixed

- **新建平台默认全是关的**：`defaultPlatformConfig` 用零值 `model.Platform` 构造
  Probe / Verdict / Failover，且不设 `advanced_enabled`，所以 `POST /platforms` 建出来的平台
  探测、判决、黑名单、换路全部不生效。实测新建平台 `advanced=false / probe=false / failover=false`，
  换路因此永远不触发（同一场景 failover 关着时 502，打开后 200 并换到另一节点）。
  现提取 `platform.ApplyNewPlatformDefaults` 作为唯一来源，bootstrap 的 Default 平台与创建接口
  共用：探测恒开、总开关开、黑名单阈值 3、复用 6h / 成功 3 次解除、failover 开（3 次 / 15s / connect）。

## v1.0.1 — 2026-10-27

### Fixed

- **全新安装的高级层全是关的**：`ensureDefaultPlatform` 用裸结构体创建 Default 平台，
  `advanced_enabled` / `probe_enabled` / `verdict_enabled` / `rehab_enabled` 全为 false、
  `probe_url` 为空、阈值与间隔全为 0，结果是**平台探测从不运行**（日志里连一轮 `platform probe …`
  都没有）。现在 bootstrap 按运行时默认值播种：探测恒开（GET `https://www.gstatic.com/generate_204`，
  通过码 200/204，间隔 30m）、总开关开、黑名单阈值 3、复用 6h / 成功 3 次解除、failover 开。
- **总开关根本无法修改**：`advanced_enabled` 不在 `platformPatchAllowedFields` 里，
  `PATCH /platforms/{id}` 直接返回 400 `field "advanced_enabled" is read-only or unknown`，
  面板上的开关点下去一定失败。已补进允许字段表。

## v1.0.0 — 2026-10-27

### 中文摘要

Resin-next 的首个发布。**版本号从 v1.0.0 重新起算，与上游 Resin 的版本线无关。**
在这一版里重构了「平台策略」：把探测、判决、黑名单、高级路由和 IP 列表收敛成一套一致的口径，
并修复了平台探测重启后停摆、成功率恒为 `-`、手动拉黑 400 三个阻塞上线的缺陷。

### Platform policy (advanced routing)

- **Advanced mode switch**：新增 `advanced_enabled`（默认开启）。关闭后平台只按基础配置过滤
  （订阅启用 + 标签 + 区域 + 有效出口 IP），策略维度、探测判决、黑名单全部不生效。
- **Probe config cleanup**：探测恒为开启，移除「应用探测」开关；删除三条死配置
  （跟随重定向、探测间隔全局化、探测范围全量）。
- **Verdict & blacklist moved into probe config**：判决与黑名单并入探测配置区；
  黑名单阈值常开；新增「黑名单复用」开关控制 rehab 行为。
- **Manual IP blacklist config removed**：删除平台的「手动 IP 黑白名单」配置项，
  迁移 `000017_platform_drop_egress_ip_filter` 清空存量数据。手动拉黑改为 IP 列表上的开关。
- **Pass-rate window**：探测通过率窗口从固定 24 小时改为任意分钟数（最小 10），
  基于样本环存储，不再依赖分桶。
- **Routing settings renamed**：界面文案「换路设置」→「高级路由设置」，「应用换路」→「应用高级路由」。

### IP list

- 列表展示 **平台过滤后的 IP**（健康 + 平台自身规则），黑名单不参与筛选 ——
  被拉黑的 IP 仍留在列表里，可随时解除、也能看到恢复情况。
- 统计行按 **IP 计数**：可用 IP / 探测失败 IP / 已拉黑 IP / 待测 IP。
- 排序支持加入时间、失败次数、探测时间（升/降），默认加入时间倒序。
- 手动拉黑保留滑动开关交互，改乐观更新，不再被全局 mutation 锁死；手动拉黑不会被自动洗白。

### Probe & verdict

- 单次探测硬超时（2× 超时配置，默认 30s），超时按失败记账并告警；每轮结束输出摘要日志
  （candidates / pass / fail / elapsed）。
- 无候选时也输出诊断日志（nodes / healthy / matched）。
- 判决台账清理协程：每 2 分钟扫描，IP 离开节点池超过 5 分钟后删除对应台账行。

### Fixed

- **平台探测重启后停摆**：`BuildFromModel` 未恢复 Probe / Verdict / Failover 配置，
  重启后 `Probe.Enabled=false`、探测 URL 为空，扫描直接跳过。
- **成功率恒为 `-`**：bootstrap 构造节点时绕过 `NewNodeEntry`，`ProbeWindow` 为 nil，
  所有探测样本被静默丢弃。新增 `InitProbeWindow()` 兜底。
- **手动拉黑返回 400**：请求体被 JSON 序列化两次，后端 `DisallowUnknownFields` 解析失败。
- **同 IP 轮换误续期**：轮换（出口 IP 不变、只换物理节点）应当保留原租约过期时间，
  只有轮换落空、真正重建租约时才按 `now + StickyTTL` 重新计时。

### Upgrade notes

> [!IMPORTANT]
> 启动时自动执行数据库迁移（`state.db` 升到 v18），包含不可逆的
> `000017_platform_drop_egress_ip_filter` 与 `000018_platform_advanced_switch`。

- 升级前先备份 `<RESIN_STATE_DIR>/state.db`。
- 迁移后无法直接用之前的版本回退，只能恢复备份。
- 平台「可用节点」的统计口径改为「健康 + 基础配置」，数字会比旧版小，属于预期。
