# Wolong — Đặc tả Kiến trúc Đa Host & Tầng Thực thi

## 1. Mục đích, Luật Thiết kế & Đối chiếu Baseline Hiện tại với Mục tiêu

### 1.1 Mục đích & Sự Nhất quán với Các Luật Thiết kế Đã Chốt

Đặc tả này định nghĩa **Kiến trúc Đa Host (Multi-Host Architecture)** quy chuẩn để mở rộng Wolong từ một daemon đơn lẻ thành cụm thực thi nhiều máy có khả năng chịu lỗi, do một control plane headless duy nhất quản trị. Đặc tả mở rộng — và tuyệt đối không nới lỏng — các bất biến đã chốt trong [`CONCEPT.md`](CONCEPT.md), [`PRD.md`](PRD.md), [`CONNECTOR-CONTRACT.md`](CONNECTOR-CONTRACT.md) và [`VIEW-PROJECTION.md`](VIEW-PROJECTION.md):

- **Nguyên tắc 4 ([`CONCEPT.md`](CONCEPT.md)) — Thẩm quyền Sống trong Sổ cái (Ledger):** Mọi seat chịu giới hạn bởi **Trần Cưỡng chế của Harness (Harness Enforcement Ceiling)** đối chiếu theo năng lực máy thực thi tự khai báo; mọi principal được phân kiểu cứng là `human` hoặc `service`; quyền ghi và chấp nhận dùng lease có rào chắn theo cơ chế **ngắt trước khi cấp (break-before-make)** (`leaseEpoch`). Một lần ghi chuyển trạng thái vào sổ cái **tuyệt đối không** bị coi là bằng chứng rằng tiến trình ở máy khác đã dừng, hook chưa phát hành, hay workspace đã bị xóa — mọi hiệu ứng vật lý từ xa đều đòi hỏi biên nhận có rào chắn tường minh.
- **Nguyên tắc 6 ([`CONCEPT.md`](CONCEPT.md)) — Phân bổ Xuyên Host Bất đối xứng & Đóng băng Fail-Closed khi Partition:** Quyền ghi và chấp nhận neo cố định vào một `home_host_id` cho mỗi task (**ghi tại chỗ / write locality**); công việc chỉ-đọc độc lập (`Scout`, `Verifier`, `Team of Reviewers`) được đẩy tự do tới bất kỳ host đủ điều kiện nào trên đúng một commit bất biến đã ghim (**đọc lưu động / read mobility**); task đang chờ nhả compute ngay lập tức; khi host bị partition, quyền ghi đóng băng fail-closed dưới TTL hiển thị rõ với lệnh `declare_dead` chỉ dành riêng cho `human`.
- **Nguyên tắc 7 ([`CONCEPT.md`](CONCEPT.md)) — Quản trị Hot-Swap Có hướng:** **Siết (Tighten)** có hiệu lực tức thì (kể cả truyền qua socket đang mở tới task đang chạy); **Ngang (Lateral)** có hiệu lực ở ranh giới tự nhiên kế tiếp trong khung do con người đặt; **Nới (Loosen)** bắt buộc phải do principal `human` xác thực áp dụng ở ranh giới tự nhiên kế tiếp.
- **Headless Core + View Projection Có phiên bản ([`VIEW-PROJECTION.md`](VIEW-PROJECTION.md)):** Core không đóng gói product Web UI, không lưu secret thô của nền tảng ngoài, và không chứa nhánh logic riêng của vendor connector. Portal bên ngoài (`<org-portal>`) và Break-Glass CLI/TUI tiêu thụ `ViewDoc v1` và Operator API có xác thực.

### 1.2 Đối chiếu Baseline Đã Cài đặt (`main@ddf4899` vs. `m12a-1@626e6b4`) với Kiến trúc Mục tiêu

Để tránh nhầm lẫn giữa các nhánh khi triển khai, năng lực baseline được tách rạch ròi giữa `main` (`ddf4899`, M8–M10) và nhánh `m12a-1` (`626e6b4`, SLP Squad Core giai đoạn 1):

| Mảng Năng lực | Baseline `main` (`ddf4899`, M8–M10) | Delta Core `m12a-1` (`626e6b4`) | Kiến trúc Đa Host Mục tiêu (`multi-host-v1.1`) |
|---|---|---|---|
| **Định danh & Xác thực Host** | `RegisterRemoteHost` (`internal/core/remote.go`), `hostOnly` + `requireBoundHost` (`internal/api/server.go:293-317`, `internal/api/host_runner.go`), `--host-token` / `--host-tokens-file` tĩnh (`internal/cli/hosttokens.go`). | Không đổi. | Lưu hash-only credential host trong ledger, gói khởi tạo dùng 1 lần có hạn (`wolong host enroll`), xoay credential giữ nguyên `hostId` (`wolong host reconnect`), `host_incarnation_id` + `connection_generation`, xóa kiểu tombstone (`remove`). |
| **Giao vận Host** | HTTP polling (`defaultInterval = 2s`, poll output cục bộ `activityPoll = 400ms`, vòng heartbeat riêng trong `internal/runner/runner.go`, `internal/runner/activity.go`, `internal/runner/heartbeat.go`). | Thêm các route poll & claim/complete `/v1/hosts/{hostId}/slp/*` (`internal/api/lead.go`). | Outbound TLS WebSocket (`/v1/hosts/{hostId}/ws`) cho **tín hiệu đánh thức (`work_available`), lệnh cancel/stop/tighten tức thì, 4 RPC cố định schema và stream tạm thời**, kết hợp **REST lũy đẳng có rào chắn generation** cho mọi thao tác claim, handback, fact, verdict và biên nhận bền vững. |
| **Nguồn Dự án & Lập lịch** | Cờ cục bộ `--repo` / `--projects-file` (`internal/cli/serve.go:769-809`); `pickHost()` (`internal/core/host.go`) chỉ kiểm tra online, không draining và `active_slots < quota_limit`. | `pickHost(kind)` lọc theo `hosts.runner_kinds`; gán home host cho task SLP mà không giữ Lead slot cố định (`626e6b4:internal/core/host.go:222-227`). | Forward-migration tạo `projects` + `host_project_sources` (lệnh & đường dẫn giữ cục bộ trên host, ledger chỉ lưu digest & trạng thái sẵn sàng), lập lịch theo sẵn sàng nguồn, `tags[]`, `runner_kinds[]`, `capabilities`, giữ chỗ cư trú bền vững (`open_tasks_limit`), `hold_open_task_on_wait` và cổng duyệt sức khỏe có số thứ tự. |
| **Đọc Lưu động Xuyên Host** | `DispatchReadOnlySeatFrom`, `ListPlacedSeats`, `CheckoutSnapshot` (`_snapshots/<slotID>`, `core.hooksPath=/dev/null`), `RecordHostReviewVerdict` (xác thực theo tên seat, chưa theo `slotId`), `ReleaseHostReadOnlySlots`. | Slot SLP bị loại khỏi danh sách placed-seat cũ; claim/complete SLP đòi hỏi home host (`626e6b4:internal/core/slp_host.go:35-42`). | WIP bare mirror chuyên dụng (`refs/wolong/wip/<taskID>/<leaseEpoch>/<fullOid>`, chỉ tạo mới bất biến) + `host.source_sync` + verdict gắn chặt `slotId`/attempt + luật claim riêng cho Peer đọc từ xa + cờ bật/tắt `crossHostReadOffload` theo dự án. |
| **Thực thi Squad SLP** | Chỉ có runner `pipeline` cố định; `wolong reopen` đã có sẵn (`internal/cli/cli.go:76-77`) dưới quyền chỉ-`human` (`internal/core/taskcmd.go:51`). | `0010_m12a_slp_squad.sql`: `tasks.runner_kind` bất biến, `seat_slots_one_writer`, `task_seats`, `seat_turns`, `lead_wake_intents`, `lead_capabilities`, `slp_ops`, `slp_candidate_ops`, `GET list_squad`; hoàn tất task tự archive seat & thu hồi capability (`626e6b4:internal/core/execution.go:835-846`). | Vòng lặp runner `slp` đầy đủ, sự kiện `seat_inbox` bất biến + gom runnable intent, `wolong-lead-mcp` (cấp token qua FD/socket kế thừa; bổ sung `open_decision`, `record_assumption`, `task_wait_ci` do Core suy dẫn), biên nhận archive workspace từ xa, bảng `task_queries` riêng cho `wolong ask`, và `wolong reopen` có kiểm chứng checkpoint. |
| **Cô lập Host & Rào chắn** | Một OS user chung; `gitEnv()` chỉ bỏ 7 biến Git định danh + `WOLONG_*` (`internal/runner/worktree.go:204-218`); `Setpgid` ở `internal/lifecycle/proctree_unix.go:29` (`proc.go` bỏ qua `ErrSurvivors`); `defaultSeatIdleTimeout = 15m`, `defaultSeatWarnAfter = 30m`, cầu dao 2 chu kỳ. | Không đổi. | Bắt buộc **tách 2 UID / tường sandbox** (UID Runner vs. UID Seat/Verify không tin cậy), `TMPDIR` ngắn theo slot (`/tmp/wl/<8-char-hash>`), Linux cgroup v2 (`cgroup.kill`) + quét đường dẫn trên macOS + cảnh báo survivor, trần telemetry do driver tự khai báo, luật phiên sửa lỗi sạch được lưu bền vững. |
| **Connector & Gia cố** | `wolong worker`, bản đồ `ConnectorTokens` (`internal/api/server.go`), bootstrap 1 `conn_local` duy nhất (`internal/cli/serve.go`); lệnh host & task chỉ-`human` (`internal/core/hostops.go:16-35`, `internal/core/taskcmd.go:51`). | Không đổi. | Token connector tách theo `connectionId`, cấm cứng autostart/reopen cho connector không tin cậy/gốc LLM, ma trận principal `human` vs. `service` nghiêm ngặt (bất biến kiểu principal), đóng khung bằng chứng mới-nhất-trước có khử giả mạo, ghép PR mở sau `done`, Edge Provider Broker ngoài Core (wrapper dùng `exec`). |

### 1.3 Kiểm kê Khoảng trống Baseline Hiện tại

Các khoảng trống cụ thể sau trong baseline hiện tại **BẮT BUỘC** phải được khép kín trước khi vận hành cụm đa máy an toàn:

1. **Tra cứu Snapshot Cục bộ & Verdict Chưa Khóa Theo Slot (`internal/runner/snapshot.go`, `internal/core/remote.go`):** `CheckoutSnapshot` chỉ tra commit trong repo cục bộ (chưa có tầng vận chuyển Git xuyên host), và `RecordHostReviewVerdict` hiện ủy quyền theo `(task, seat, host, epoch, SHA)` thay vì `slotId` bất biến.
2. **Lập lịch Thiếu Thông tin, Thiếu Bảng `projects` & Chưa Ép Cư trú (`internal/core/host.go`, `internal/store/migrations/`):** `pickHost()` chưa ép `open_tasks_limit`, chưa kiểm tra sẵn sàng repo dự án, `tags[]`, hay sức khỏe host; migration `0001`–`0010` chưa có bảng `projects`; cấu hình routing hiện kiểm chứng driver trên registry cục bộ của Core (`internal/core/config.go:669-681`) thay vì danh mục toàn cụm.
3. **Thiếu Ranh giới Tin cậy Bên trong Host (`internal/runner/worktree.go`, `internal/harness/proc/proc.go`):** Runner, seat và `VerifyCmd` dùng chung một OS UID và `HOME`; `gitEnv()` chỉ lọc 7 biến Git cụ thể (bỏ lọt `GIT_SSH_COMMAND` và `GIT_CONFIG_*`) cộng `WOLONG_*`; `proc.go` bỏ qua lỗi `ErrSurvivors` của `KillTree`; test ghi trực tiếp vào `/tmp` dùng chung.
4. **Độ trễ Polling & Thiếu Rào chắn Incarnation (`internal/runner/runner.go`, `internal/runner/heartbeat.go`, `626e6b4:internal/core/slp.go`):** Chu kỳ poll `2s` gây trễ điều phối/hủy; `heartbeat.go:64-73` lặp lại epoch bị thiếu từ phản hồi của Core mà không chứng minh đang giữ tiến trình/workspace cục bộ; `ReconcileHostTurns` ngắt toàn bộ turn khi kết nối lại mà không phân biệt incarnation runner hay generation kết nối.
5. **Khoảng trống Vòng đời, Delivery, Bằng chứng & Telemetry Harness (`internal/core/execution.go`, `internal/core/lifecycle.go`, `internal/core/signal.go`, `internal/harness/`):**
   - `CompleteTaskWithDelivery` để `lifecycle_tier = 'ACTIVE'`, trong khi `SweepLifecycle` đòi hỏi `PARKED` để làm mới claim và kết thúc archive, còn hook dọn dẹp cục bộ trả no-op cho host từ xa (`internal/cli/localhost.go:142-147`).
   - `tasks.checkpoint_ref` là ID hàng `ckpt_…` chưa có cột commit-OID hay biên nhận xuất bản (`0003_leases_quotas_lifecycle.sql:103-113`), và delivery chạy trước khi hoàn tất mà thiếu trạng thái `delivery_uncertain` khi mất ACK.
   - `correlate()` (`internal/core/signal.go`) bỏ qua task `done`; `signalBody()` ghép cũ-trước không có khung nguồn gốc hay khử chuỗi giả mạo; `internal/harness/harness.go` chưa có interface streaming để đếm tool-call/compaction.
   - `localTokenFile` (`internal/cli/serve.go`) chỉ khởi tạo 1 connector cục bộ và cấp quá rộng hạng mức decision cho `service`; `internal/store/store.go:164-172` cho phép bootstrap đổi kiểu của một principal đã tồn tại.

---

## 2. Kiến trúc Hình Sao 4 Tầng Chỉ Kết nối Ra Ngoài (Hub-and-Spoke Outbound-Only)

Triển khai đa host của Wolong tuân theo **kiến trúc hình sao 4 tầng** nghiêm ngặt với **kết nối điều khiển chỉ đi ra ngoài** từ các host thực thi tới một Control Plane Core headless duy nhất:

<p align="center">
  <img src="../assets/multi-host-topology.svg" alt="Kiến trúc Đa Host Hình sao 4 tầng của Wolong: Hệ sinh thái Bên ngoài, Tầng Biên & Connector, Wolong Core Headless duy nhất với SQLite WAL, kênh TLS WebSocket & REST có rào chắn chỉ đi ra ngoài, và Cụm Host Thực thi cô lập 2-UID bắt buộc" width="100%">
</p>

### 2.1 Trách nhiệm Từng Tầng

1. **Tầng 1 — Hệ sinh thái Bên ngoài:** Hệ thống quản lý ticket, Git remote/CI chuẩn, kênh chat nhóm, portal cho người dùng (`<org-portal>`) và Break-Glass CLI/TUI có xác thực (`wolong top/ps/tail/why/doctor/decide/stop/drain`).
2. **Tầng 2 — Tầng Biên & Connector (Ngoài Binary Core):**
   - **Shared Connector Worker Pool (`wolong worker`):** Chạy ở tiến trình OS tách biệt với token cô lập theo từng `connectionId`, hàng đợi bền vững, giới hạn tốc độ và cầu dao ngắt mạch ([`CONNECTOR-CONTRACT.md`](CONNECTOR-CONTRACT.md)).
   - **Lớp Tương thích Portal Bên ngoài (Compatibility Shim):** Adapter chuyển tiếp dịch các endpoint portal cũ sang `ViewDoc v1` và **Config API ghi thẳng vào Core (write-through)** (quyền sở hữu cấu hình BẮT BUỘC phải chuyển sang Core cho từng dự án di cư trước khi cắt thẩm quyền khởi tạo, theo [`PRD.md`](PRD.md) Mục 7).
   - **Hạ tầng Biên Tùy chọn:** Provider Subscription / Rate-Limit Broker cấp cụm (Mục 8.5) và **WIP Bare Mirror chuyên dụng / Git Gateway cô lập credential** (Mục 5.2).
   - **Operator MCP Seam (Chỉ-đọc + Siết Có Phạm vi):** Cung cấp truy vấn sổ cái (`ViewDoc`, `TailView`, `why`, `doctor`) và chỉ các thao tác **Siết (Tighten)** được cấp phép tường minh (Mục 8.3); từ chối cứng bằng code mọi thao tác **Nới (Loosen)**, `start_gate`, `decide`, hay ghi mã nguồn.
3. **Tầng 3 — Wolong Core Headless Duy nhất (`<control-plane-host>`):** Nắm giữ sổ cái SQLite chuẩn duy nhất (`modernc.org/sqlite`, chế độ WAL trên ổ đĩa bền vững kèm sao lưu liên tục) và mọi chuyển đổi trạng thái có thẩm quyền.
4. **Tầng 4 — Cụm Host Thực thi (`host-primary`, `host-worker-1`, `host-worker-2`, ...):** Mỗi host áp đặt **tường 2-UID / sandbox bắt buộc** tách biệt tiến trình giám sát `wolong host-runner` mang credential (UID A) khỏi các harness và lệnh kiểm chứng không tin cậy (UID B).

### 2.2 Các Điều Cấm Cứng của Topology & Danh sách Egress Tầng Dữ liệu Được phép

- **Không Cổng Điều khiển Đi Vào Worker:** Toàn bộ **kết nối control-plane** đều là TLS đi ra ngoài từ host thực thi tới `<control-plane-host>`. Worker không bao giờ mở cổng điều khiển lắng nghe, và Core không bao giờ gọi ngược vào worker qua SSH, reverse tunnel hay webhook đi vào.
- **Liệt kê Tường minh Egress Tầng Dữ liệu:** Ngoài kênh TLS điều khiển tới Core, host thực thi chỉ được phép kết nối ra ngoài tới: (a) Git source remote chỉ-đọc đã cấu hình hoặc Git Gateway cô lập credential, (b) WIP Bare Mirror chuyên dụng (chỉ UID A), (c) endpoint nhà cung cấp LLM đã cấu hình hoặc Edge Provider Broker, và (d) các registry gói phụ thuộc được cấp trắng tường minh cho `VerifyCmd` cục bộ trên host.
- **Không Chuỗi Chuyển tải Ngang Host-tới-Host:** Host thực thi không bao giờ tự chuyển việc, chuyển credential hay điều phối seat sang host anh em. Mọi quyết định đặt chỗ, offload đọc và chuyển giao đều do scheduler của Core phán quyết tập trung.
- **Không File Trạng thái Rời rạc Làm Nguồn Sự thật:** Các file cục bộ của runner chỉ là gợi ý khôi phục sau sự cố. Trạng thái chuẩn chỉ nằm duy nhất trong sổ cái SQLite của Core.

---

## 3. Kênh Điều khiển WebSocket Bền vững Chỉ Đi Ra Ngoài (`/v1/hosts/{hostId}/ws`)

### 3.1 Bất biến Tách Trách nhiệm (WS Đánh thức & Stream + REST Lũy đẳng cho Ghi Bền vững)

> **BẤT BIẾN (Giao vận, Không bao giờ là Kho Trạng thái; Claim Qua REST Lũy đẳng):** WebSocket `/v1/hosts/{hostId}/ws` chỉ truyền **tín hiệu đánh thức độ trễ thấp (`work_available`), lệnh hủy/siết tức thì (`cancel_turn`, `stop_lease`, `tighten`), 4 lệnh `host_rpc` cố định schema và telemetry tạm thời (`seat_stream`, `health_sample`)**. **Kênh WS TUYỆT ĐỐI KHÔNG đẩy các turn đã claim không thể khôi phục hay token hiện-một-lần, và KHÔNG BAO GIỜ giữ trạng thái bền vững.** Mọi thay đổi sổ cái bền vững — claim turn hoặc placed slot, xác nhận chạy turn Lead, ghi bằng chứng kiểm chứng hay phán quyết review, xác nhận dừng, hoặc hoàn tất turn — **BẮT BUỘC** thực hiện qua REST lũy đẳng, có rào chắn theo `connectionGeneration` và `leaseEpoch`, mang `operationId` ngữ nghĩa cùng hash payload yêu cầu. Các lần gửi lại giống hệt trả về đúng ACK đã lưu; payload mâu thuẫn trên cùng `operationId` bị từ chối (`409 idempotency_conflict`). Đứt WebSocket hoặc Core khởi động lại ở bất kỳ byte nào đều giữ sổ cái khôi phục được toàn vẹn mà không mất handback hay treo token hiện-một-lần.

### 3.2 Incarnation & Generation Kết nối, Đàm phán Giao thức, Keepalive & Kết nối lại

1. **Xác thực & Ràng buộc Host:** Host quay số `wss://<control-plane-host>/v1/hosts/{hostId}/ws` kèm `Authorization: Bearer <hostToken>`. Core áp dụng `hostOnly` và `requireBoundHost` giống hệt HTTP host route (`403 host_not_bound` / `403 wrong_credential_type`).
2. **Runner Incarnation & Generation Kết nối (Chặn 2 Tiến trình Dưới Cùng 1 Lease):**
   - Mỗi lần khởi động tiến trình, `host-runner` sinh mới `hostIncarnationId` (UUIDv7) chỉ giữ trong bộ nhớ.
   - Trong khung `hello`, host gửi `{ hostIncarnationId, minProtocolVersion, maxProtocolVersion, agentVersion, runnerKinds, harnesses, capabilities, tags, projectSourcesDigest, activeWork }`, trong đó `activeWork` liệt kê **các đơn vị thực thi đang sống đã kiểm chứng cục bộ** (`heldLeases[{ taskId, leaseEpoch, workspaceGeneration, activeTurnIds[] }]`, `activeReadOnlySlotIds[]`, `inFlightCleanups[]`, `inFlightDeliveries[]`). Runner **TUYỆT ĐỐI KHÔNG** bịa hoặc lặp lại một epoch từ phản hồi của Core mà nó không tự kiểm chứng được qua lock workspace và bảng tiến trình cục bộ.
   - Core cấp một **`connectionGeneration`** tăng đơn điệu (lưu bền vững tại `hosts.connection_generation` cùng `hosts.incarnation_id`) khi chấp nhận bắt tay, và trả về `{ selectedProtocolVersion, connectionGeneration, acceptedLeases, revokeLeases, pendingStops, effectiveTightenRev }` trong `hello_ack`.
   - **Rào chắn Generation:** Mọi khung WS tiếp theo, mọi mutation REST và mọi callback ngắt kết nối WS đều mang hoặc được đối chiếu với `hosts.connection_generation`. Khung cũ hoặc callback `onclose` đến trễ của socket đã bị thay thế sẽ bị bỏ qua và không bao giờ làm partition kết nối đang hoạt động.
   - **Kết nối lại Cùng Tiến trình vs. Tiến trình Thay thế:**
     - Cùng `hostIncarnationId`: rớt mạng tạm thời; Core rã đông các lease khớp `(taskId, leaseEpoch)` trong `activeWork` sau khi phát lại mọi `stop_requested` hoặc `tighten` đang treo.
     - Khác `hostIncarnationId` (host khởi động lại hoặc tiến trình thứ hai nối vào bằng cùng credential): Core **TUYỆT ĐỐI KHÔNG** âm thầm giải phóng một write turn đang hoạt động chỉ vì nó bị thiếu trong `activeWork`. Core đóng băng/chặn cấp writer thay thế cho tới khi runner chứng minh được miền thực thi cũ đã giải thể (qua biên nhận cgroup/lock generation workspace) hoặc principal `human` thực hiện `declare_dead`.
3. **Đàm phán Giao thức:** Core chọn `selectedProtocolVersion = min(coreMax, hostMax)` nếu giao `[coreMin, coreMax] ∩ [minProtocolVersion, maxProtocolVersion]` khác rỗng. Chỉ từ chối bắt tay (`protocol_version_unsupported`) khi giao rỗng. Từ chối được ghi nhận gắn với **lần kết nối bị từ chối** (`lastRejectedProtocolVersion`, `lastRejectedAt` trong `ViewDoc`) và **TUYỆT ĐỐI KHÔNG** làm partition một socket đang khỏe mạnh ở generation mới hơn. Host bị từ chối hoặc đã `dead` không bao giờ bị heartbeat REST cũ âm thầm kéo lại `online` — WS và REST dùng chung **một hạn liveness và một cổng duyệt giao thức thống nhất**.
4. **Keepalive & Hạn Liveness Thống nhất:** Core và Host trao đổi Ping/Pong WebSocket mỗi **15 giây** với hạn liveness thống nhất **45 giây** (khớp `HostHeartbeatTimeout` trên cả WS lẫn REST dự phòng). Khi Core khởi động lại, mọi host bắt buộc phải hoàn tất bắt tay `hello`/`hello_ack` mới trước khi nhận việc mới.
5. **Kết nối lại Theo Backoff Có Jitter Giữ nguyên `hostId`:** Khi đứt kết nối, `host-runner` nối lại theo backoff mũ có trần (`1s` → `30s`, jitter `±25%`), giữ nguyên tuyệt đối `hostId` và `hostIncarnationId`. Trong lúc mất kết nối, runner từ chối mở write turn mới hoặc khởi phát hiệu ứng delivery bên ngoài.
6. **Tương thích Pure-Go:** Cả Core và `host-runner` BẮT BUỘC dùng thư viện WebSocket thuần Go (ví dụ `github.com/coder/websocket`) không phụ thuộc CGO, bảo toàn cross-build `CGO_ENABLED=0` cùng `modernc.org/sqlite`.

### 3.3 Các Lớp Khung 2 Chiều & Giới hạn Stream Tạm thời

Mọi thông điệp tầng ứng dụng trên WS dùng chung khung JSON chuẩn (`camelCase`):

```json
{
  "protocolVersion": 1,
  "connectionGeneration": 14,
  "frameId": "frm_01J9Z4K2M",
  "type": "work_available",
  "sentAt": 1796000000000,
  "payload": {}
}
```

| Chiều | `type` khung | Mục đích & Ngữ nghĩa Quy chuẩn |
|---|---|---|
| **Core → Host** | `work_available` | Tín hiệu đánh thức không bền vững (`{ scopes: ["slp" \| "pipeline" \| "placed" \| "query" \| "cleanup"] }`). Host lập tức claim việc có thể chạy qua REST lũy đẳng (`POST /v1/hosts/{hostId}/claims`). Xóa độ trễ poll 2s mà không gặp rủi ro mất claim hay mất token hiện-một-lần khi đứt WS. |
| **Core → Host** | `cancel_turn` | Hủy tức thì turn đang chạy hoặc read-only slot (`{ attemptId \| turnId \| slotId, leaseEpoch, reason }`). Host diệt miền cô lập của slot và báo trạng thái cuối qua REST lũy đẳng. |
| **Core → Host** | `stop_lease` | Truyền lệnh `stop_requested` hoặc thu hồi lease đang chờ cho `(taskId, leaseEpoch)`. Host diệt toàn bộ tiến trình của task và gửi `stop_confirmation` có rào chắn qua REST. |
| **Core → Host** | `tighten` | Thực thi Siết tức thì (`CONCEPT.md` Nguyên tắc 7): `{ configRev, action: "quota" \| "drain" \| "quarantine_driver" \| "revoke_lead_cap", ... }`. Được phát lại trong `hello_ack` khi nối lại. |
| **Core → Host** | `host_rpc` | Gọi một trong bốn Host Control RPC cố định schema (Mục 7.1) với `{ requestId, operationId, method, deadlineMs, params }`. |
| **Host → Core** | `seat_stream` | **Tuyệt đối tạm thời (ephemeral):** luồng dòng tail đã chọn lọc, đã che secret và bộ đếm telemetry khai báo (`{ taskId, seatId, turnId, seq, lines[], counters? }`). Lưu trong bộ đệm vòng giới hạn trong RAM của Core theo từng turn đang chạy (tối đa `10 dòng/giây` mỗi turn, `512 byte/dòng`, trần `200 dòng`) và phát tới client đang theo dõi live tail — **không bao giờ mở transaction SQLite cho từng dòng** và **không kích phát `view_changed` toàn cục**. Core chỉ gom ghi tối đa 1 tóm tắt tail vào SQLite mỗi `15s` hoặc khi turn kết thúc (bảo vệ kết nối đơn `SetMaxOpenConns(1)` của SQLite). |
| **Host → Core** | `health_sample` | Khung telemetry đánh số thứ tự (`{ hostIncarnationId, sampleSeq, freeRamMb, freeTmpMb, freeWorkspaceMb, load1m, activeProcessGroups, harnessStatus }`, mặc định mỗi `30s`). Core đóng dấu `receivedAt` bằng đồng hồ riêng của Core. |
| **Hai chiều** | `hello` / `hello_ack` / `host_rpc_result` / `frame_ack` | Bắt tay phiên, cấp generation, phản hồi RPC và xác nhận tầng giao vận. |

### 3.4 Máy Trạng thái Partition Fail-Closed, Pause, Stop & Revocation

Stop, pause, partition và thu hồi bởi con người có ngữ nghĩa sổ cái **tách biệt nhau** và không bao giờ bị đánh đồng:

| Chuyển trạng thái | Tác nhân & Thẩm quyền | Hiệu lực lên Lease & Capability | Xác nhận Host / Khôi phục |
|---|---|---|---|
| **Partition (`frozen_partition`)** | Đứt WS hoặc quá hạn liveness `45s` | Task ghi đóng băng kèm `waitDeadlineAt` hiển thị (`partitionTTL`); mọi `lead_capabilities` đang mở bị **thu hồi ngay lập tức**; các read-only slot đặt trên host được thu hồi sau timeout. | Đứt kết nối **không bao giờ** là chết tiến trình. Nối lại cùng `hostIncarnationId` + khớp epoch rã đông các task chưa bị dừng; turn Lead bị thu hồi token khi partition phải kết thúc sạch và thay bằng turn mới (không bao giờ hồi sinh token cũ). |
| **Pause (`task.pause`)** | `human` Operator (`POST /v1/tasks/{id}/commands`) | Kết thúc ngay lease hiện tại (`task_leases.state = 'ended'`), thu hồi `lead_capabilities`, giữ task ở trạng thái parked. | Không chờ `stop_confirmation` (pause không đặt `stop_requested`). Tiếp tục chạy sẽ tăng `lease_epoch + 1`. |
| **Stop (`stop_requested` → `host_confirmed_stopped`)** | `human` Operator (`task.stop`) | Đặt `stop_state = 'stop_requested'`, thu hồi `lead_capabilities`, gửi `stop_lease` qua WS (và phát lại trong `hello_ack`). | Chỉ trạng thái `stop_requested` đang chờ mới chấp nhận `stop_confirmation` khớp `(taskId, leaseEpoch)`, chuyển sang `host_confirmed_stopped`. Chuyển host bị chặn tới khi có xác nhận hoặc `declare_dead`. |
| **Thu hồi bởi Con người (`declare_dead`)** | Chỉ `human` Operator (`host.declare_dead` bắt buộc kèm lý do trên host không liên lạc được) | Đánh dấu host `dead`, ghi `stop_state = 'lease_revoked_unconfirmed'` (không bao giờ ghi `"killed"`), thu hồi credential host + đóng ngay WS đang mở, chưa tự tăng epoch. | Lệnh `resume`/`reopen` tiếp theo của `human` tăng `lease_epoch + 1` và đặt trên host còn sống. |

### 3.5 CLI Khởi tạo Host, Vòng đời Credential & Gỡ bỏ

Core **không bao giờ lưu credential thô của host** (`PRD.md:62`); sổ cái chỉ lưu mã băm mật mã (`SHA-256`) kèm trạng thái khởi tạo dùng-một-lần nguyên tử:

| Lệnh CLI | Người chạy | Hành vi Quy chuẩn |
|---|---|---|
| `wolong host enroll --bootstrap-file <path>` *(hoặc `--bootstrap-env <VAR>`)* | Operator trên host thực thi (UID A) | Tiêu thụ gói khởi tạo riêng tư, **dùng 1 lần, TTL `<= 15 phút`** do principal `human` cấp qua Core (`POST /v1/hosts/{hostId}/enrollment-bundle`). Gói ghim dấu vân tay TLS CA/SPKI của Core (`coreTlsPin`). Trao đổi nguyên tử lấy host token cố định lưu `0600` trong thư mục riêng của UID A (UID B không đọc được). Runner **xóa ngay file gói khởi tạo** (hoặc unset biến env) sau khi đổi xong. |
| `wolong host reconnect [--bootstrap-file <path>]` | `human` admin + Operator trên host thực thi | Thực hiện **xoay credential song song hai bản hợp lệ** (token mới do `human` admin cấp, token cũ còn hiệu lực trong cửa sổ chuyển tiếp giới hạn hoặc bị thu hồi ngay khi `hello_ack` thành công) đồng thời **giữ nguyên tuyệt đối `hostId`**. Thu hồi credential lập tức đóng mọi WS đang dùng credential đó. |
| `wolong host install-service` | Operator trên host thực thi | Cài đặt dịch vụ nền non-root (`systemd` kèm cgroup v2 slice riêng trên Linux; `launchd` trên macOS) chạy `wolong host-runner` dưới UID A. |
| `wolong host drain <hostId>` | `human` Operator *(hoặc `service` Tighten có cấp quyền tường minh — Mục 8.3)* | Đặt `hosts.draining = 1` và đẩy `tighten` qua WS; ngừng nhận task mới và read-only offload mới, vẫn cho phép tiếp tục an toàn có giới hạn với các task đang cư trú (Mục 4.3). |
| `wolong host remove <hostId>` | Chỉ `human` Operator | **Đánh dấu tombstone** host (`status = 'decommissioned'`; **không bao giờ hard-delete** các hàng đang được `seat_slots`/`usage_ledger` tham chiếu và **không tái sử dụng `hostId`**). Thu hồi toàn bộ credential và đóng generation WS đang sống. Gỡ bỏ êm dịu từ chối (`host_work_present`) khi còn bất kỳ write lease hoạt động, remote read slot, biên nhận cleanup đang chờ, checkpoint chưa xuất, hay bản ghi `delivery_uncertain`; ép bỏ buộc dùng `--force-abandon` và gắn cờ hiển thị rõ phần việc không thể khôi phục. |

---

## 4. Tách Rời Host ↔ Nguồn Dự án & Lập lịch Đa Host

### 4.1 Tách Định danh Máy khỏi Liên kết Dự án (`projects` & `host_project_sources`)

Để xóa tình trạng lệch `--projects-file` cục bộ **mà không tạo ra lỗ hổng thực thi mã từ xa (RCE) từ Core xuống host**, các chuỗi lệnh thực thi và đường dẫn hệ thống file giữ **tuyệt đối cục bộ trên host**, trong khi Core theo dõi định danh dự án, phiên bản liên kết mong muốn và digest hồ sơ đã kiểm chứng:

```sql
-- Forward migration tạo và backfill bảng projects từ các connections/tasks hiện có
CREATE TABLE projects (
  project_id       TEXT    PRIMARY KEY,
  canonical_remote TEXT    NOT NULL DEFAULT '',   -- chỉ để đối chiếu chính sách / thông tin
  wip_remote       TEXT    NOT NULL DEFAULT '',   -- URL WIP bare mirror chuyên dụng (tùy chọn)
  delivery_mode    TEXT    NOT NULL DEFAULT 'none' CHECK (delivery_mode IN ('none','local_rebase_merge','hook')),
  artifact_excludes_json TEXT NOT NULL DEFAULT '[]',
  updated_at       INTEGER NOT NULL
);

-- Ledger chỉ theo dõi trạng thái sẵn sàng và digest profile đã duyệt; TUYỆT ĐỐI KHÔNG lưu lệnh shell thô hay đường dẫn tùy ý
CREATE TABLE host_project_sources (
  host_id              TEXT    NOT NULL REFERENCES hosts(host_id),
  project_id           TEXT    NOT NULL REFERENCES projects(project_id),
  binding_rev          INTEGER NOT NULL DEFAULT 1,
  observed_rev         INTEGER NOT NULL DEFAULT 0,
  execution_profile_id TEXT    NOT NULL DEFAULT '',   -- chọn hồ sơ cục bộ đã được admin host phê duyệt
  verify_cmd_digest    TEXT    NOT NULL DEFAULT '',   -- SHA-256 host báo về & ghi vào task_facts
  delivery_hook_digest TEXT    NOT NULL DEFAULT '',   -- SHA-256 host báo về & ghi vào delivery_intents
  base_branch          TEXT    NOT NULL DEFAULT '',
  status               TEXT    NOT NULL CHECK (status IN ('ready','syncing','missing','error','disabled')),
  last_synced_at       INTEGER,
  last_error           TEXT    NOT NULL DEFAULT '',
  updated_at           INTEGER NOT NULL,
  PRIMARY KEY (host_id, project_id)
);
```

- **Thẩm quyền Cục bộ trên Host cho Lệnh & Đường dẫn (Khép Lỗ hổng RCE khi Core bị Chiếm):**
  - Mỗi host thực thi duy trì tệp manifest hồ sơ cục bộ thuộc quyền root/admin (ví dụ `/etc/wolong/profiles.json`, UID A chỉ đọc, UID B không đọc/không ghi) ánh xạ `(projectId, executionProfileId)` → `{ repoPath, allowedRemoteUrl, verifyCmd, deliveryHook, safeEnvKeys[] }`.
  - Core **TUYỆT ĐỐI KHÔNG** gửi chuỗi shell thô (`verify_cmd`, `delivery_hook`), `repoPath`, hay `remoteUrl` qua mạng. Core chỉ chọn `(projectId, executionProfileId, bindingRev)`.
  - Host tính mã băm SHA-256 của `verifyCmd` và `deliveryHook` cục bộ, báo cáo trong `hello` / `host.source_sync`, và Core ghi lại các digest đó vào `host_project_sources` và `task_facts`. Mọi thay đổi `verify_cmd_digest` hoặc `execution_profile_id` đều đòi hỏi **phê duyệt của `human` thuộc nhóm Loosen** (ngăn việc âm thầm vô hiệu hóa Evidence Floor bằng `verify_cmd = "true"`).
  - Kết quả `host.source_sync` cũ có `observed_rev < binding_rev` hoặc thuộc liên kết `disabled` **TUYỆT ĐỐI KHÔNG** được phép chuyển nguồn sang `ready`.
- **Hai Chế độ Cấp phát:**
  1. **Checkout Cục bộ Có sẵn:** Admin host ánh xạ `projectId` tới `repoPath` cục bộ trong `/etc/wolong/profiles.json`; `host-runner` xác thực repo Git và báo `status = 'ready'`.
  2. **Clone Từ xa Có Kiểm soát (`--clone`):** Admin host khai báo `allowedRemoteUrl` + thư mục gốc clone trong `/etc/wolong/profiles.json`; admin `human` kích hoạt liên kết trên Core; Core đặt `status = 'syncing'` và gửi `host.source_sync` (`mode: "clone"`, `projectId`, `bindingRev`); host clone strictly từ remote được phép cục bộ vào thư mục quản lý và báo `status = 'ready'`.

### 4.2 Đầu vào Lập lịch Đa Host & Đặt Chỗ Scout Tiền-Thẩm quyền

Core đánh giá năm đầu vào bên trong giao dịch lập lịch một-người-ghi:

1. **Sẵn sàng Nguồn Dự án:** `host_project_sources.status = 'ready'` và `observed_rev = binding_rev` cho `(host_id, task.project_id)`.
2. **Nhãn Gắn kết Host `tags[]`:** Nhãn `hosts.tags` của host BẮT BUỘC thỏa bộ lọc `project.requiredHostTags`.
3. **Tương thích Loại Runner (`runner_kinds[]`):** `hosts.runner_kinds` BẮT BUỘC chứa `tasks.runner_kind` (`"pipeline"` hoặc `"slp"`).
4. **Harness & Trần Cưỡng chế:** Cấu hình routing được kiểm chứng trên **danh mục driver toàn cụm** (không phải danh sách binary cục bộ trên máy Core), và khi nhận seat thực tế Core kiểm tra `hosts.capabilities` của host đích qua `harness.EnforceCeiling`.
5. **Quota Kép & Sức khỏe Thời gian thực:** Host BẮT BUỘC `online`, `draining = 0` (với task mới/offload mới), vượt qua Cổng Duyệt Theo Sức khỏe (Mục 4.5), còn `seat_slots`, và (khi đặt cư trú task mới) còn hạn mức giữ chỗ `open_tasks_limit`.

**Đặt Chỗ Scout Tiền-Thẩm quyền (Epoch `0`, Chưa Có Home Host):** Một task mơ hồ đi vào điều tra chỉ-đọc **chưa có `home_host_id`, chưa có write lease (`lease_epoch = 0`), và chưa có WIP commit**. Core đặt Scout tiền-thẩm quyền lên bất kỳ host đủ điều kiện nào có nguồn `ready` cho `task.project_id`, ghim đúng OID HEAD gốc chuẩn (`full 40/64-char OID`) và chỉ tính **một `seat_slot` chỉ-đọc** — không bao giờ tạo giả write lease hay đòi push WIP.

### 4.3 Tách Biệt Hai Hạn mức Quota, Giữ chỗ Cư trú Bền vững & Đảm bảo Tiến triển ở Quota-1

| Chiều Quota | Bảng & Bộ đếm Chuẩn | Bảo vệ Tài nguyên Nào | Tính Khi Nào | Giải phóng Khi Nào |
|---|---|---|---|---|
| **Cư trú Đĩa / Workspace** | `hosts.open_tasks_limit` so với các hàng hoạt động trong **`host_task_residencies(host_id, task_id, workspace_generation, state)`** (`state IN ('reserved','evicting')`) | Dung lượng đĩa host hạn chế (worktree, build cache, thư mục phụ thuộc) | Task mới được gán home trên `host_id` (hoặc task cold-park lấy lại cư trú khi thức dậy) | **Chỉ sau khi** `host.cleanup` trả biên nhận dọn dẹp đã xác thực (không giải phóng sớm lúc `done` trước khi đĩa thật sự được thu hồi). Giữ nguyên `openTasksCount` của `ViewDoc` và bổ sung `residencyCount` tùy chọn. |
| **Đồng thời Compute Sống** | `hosts.quota_limit` so với `COUNT(*)` của `seat_slots WHERE host_id=? AND state='active'` | CPU, RAM và tiến trình OS harness đang chạy ngay lúc này | Khi một turn seat, tác vụ verify (tính vào ngân sách verify tường minh), hoặc placed read-only slot claim compute | Ngay lập tức khi turn/slot kết thúc, lỗi, hủy hoặc nhường lượt (`0` tiến trình, `0` RAM giữa các turn). |

**Đảm bảo Tiến triển ở `quota_limit = 1` và `open_tasks_limit = 1`:**
- Phân tách rõ **cư trú mới**, **tiếp diễn công việc đang cư trú**, và **chuyển trạng thái không dùng compute**:
  - Lead SLP khi điều phối chỉ đưa việc Peer vào hàng đợi rồi **nhả compute slot trước khi Peer chạy** (không bao giờ ngồi chờ con trong khi giữ slot cuối cùng).
  - Lead pipeline đang chờ review độc lập vào trạng thái chủ đích không dùng compute (`leadIdle`) để nhường slot duy nhất cho reviewer.
  - Mọi yêu cầu compute cạnh tranh trong **một hàng đợi lập lịch có thứ tự thống nhất** với các lớp ưu tiên rõ ràng (`review/tiếp diễn đang dở` > `cư trú thức dậy` > `việc mới`), phân xử đồng hạng FIFO và cơ chế aging chống đói để việc thức dậy không bao giờ bỏ đói việc mới vô hạn.
  - Trên home host đang `draining` hoặc `degraded` khi `crossHostReadOffload = false`, các bước tiếp diễn an toàn có giới hạn (ví dụ chạy reviewer chỉ-đọc cuối cùng để hoàn tất và xả cạn task) được phép chạy dưới hạn mức tiếp diễn riêng hoặc hiện rõ trạng thái `blocked_home_draining` gợi ý checkpoint+chuyển host — **tuyệt đối không** bào mỏng Evidence Floor.
  - Đặt `open_tasks_limit = 0` tạm dừng nhận cư trú mới gọn gàng; hạ hạn mức xuống dưới số cư trú hiện tại vẫn bảo lưu (grandfather) các task đang cư trú mà không ép giết.

### 4.4 Chính sách Theo Dự án `hold_open_task_on_wait`

Khi một task có quyền ghi đi vào trạng thái chờ (`parked_needs_decision`, `parked_blocked`, hoặc `parked_waiting` như chờ CI):

- **Compute slot LUÔN nhả ngay lập tức (`0` tiến trình hoạt động, `0` RAM hoạt động).**
- **Việc giữ chỗ cư trú do cờ `hold_open_task_on_wait` (`boolean`, mặc định `true`) theo dự án quy định:**
  - **`hold_open_task_on_wait: true` (Warm Park):** Task giữ nguyên hàng `host_task_residencies` và worktree cục bộ trên `home_host_id`. Khi thức dậy sẽ tái sử dụng thẳng cư trú cũ (không tự deadlock bởi chính giữ chỗ của mình).
  - **`hold_open_task_on_wait: false` (Cold Park + Dọn đĩa):** Chỉ được phép khi có backend checkpoint bền vững (WIP mirror). Trước khi dọn, Core checkpoint task (bảo toàn thay đổi chưa commit hợp lệ dưới dạng checkpoint `dirty_wip`, hoặc từ chối dọn nếu không thể checkpoint an toàn), gửi `host.cleanup` có rào chắn generation để xóa worktree, và chỉ giải phóng hàng `host_task_residencies` **khi có biên nhận cleanup**. `home_host_id` được giữ lại làm ưu tiên lập lịch. Khi gỡ chặn, task vào hàng đợi thống nhất với `wake_priority`, lấy lại cư trú nguyên tử trước khi khôi phục worktree, và tăng `lease_epoch + 1` nếu đặt sang host khác.

### 4.5 Cổng Duyệt Theo Sức khỏe (Đánh số Thứ tự & Chống Dao động)

`host-runner` gửi khung `health_sample` có số thứ tự (`hostIncarnationId`, `sampleSeq` đơn điệu, mặc định `30s`) và trả lời `host.health` theo yêu cầu. Core loại bỏ mẫu đến muộn (`sampleSeq <= lastSampleSeq` của incarnation hiện tại), đánh giá độ tươi tuyệt đối theo **đồng hồ nhận của chính Core**, và kiểm tra ngưỡng trước mỗi lần đặt chỗ:

```json
{
  "minFreeRamMb": 2048,
  "minFreeTmpMb": 4096,
  "minFreeWorkspaceMb": 8192,
  "maxSampleAgeSec": 90,
  "maxAdmissionsPerSample": 2
}
```

- **Chặn khi Suy giảm:** Dưới bất kỳ ngưỡng nào hoặc quá `maxSampleAgeSec` → đánh dấu `healthStatus = "degraded"`, chặn đặt task mới và read-only offload mới (`waitingReason: "host_health_degraded"`), đồng thời phát cảnh báo vận hành (`host_low_ram`, `host_low_tmp`, `host_low_disk`, `host_health_stale`).
- **Hãm nhịp Nhận việc:** Tối đa `maxAdmissionsPerSample` lượt nhận mới (hoặc theo mức đặt trước RAM/đĩa cấu hình) được duyệt giữa hai mẫu `health_sample` mới, ngăn hiện tượng nhận dồn vượt tải dựa trên một con số trống cũ.
- **Độ trễ Phục hồi (Hysteresis):** Chỉ mở lại nhận việc khi **hai khung `health_sample` riêng biệt, mới hơn đơn điệu** đều vượt ngưỡng phục hồi (`+15%` biên dự phòng).

---

## 5. Ghi Tại Chỗ, Đọc Lưu Động Xuyên Host & Giao vận WIP Mirror Bất biến

### 5.1 Ghi Tại Chỗ, Bảo vệ Một Người Ghi & Ngữ nghĩa Delivery Đa Host

1. **Một Home Host & Một Lease Epoch:** Chỉ `tasks.home_host_id` ở đúng `tasks.lease_epoch` và `connection_generation` hiện hành mới được chạy write seat, thực hiện kiểm chứng/delivery ứng viên, hoặc gọi `CompleteTask`.
2. **Bố cục Worktree Xác định & Generation:** Trên `home_host_id`, workspace có quyền ghi của task luôn là `<WorkspaceRoot>/<taskID>` trên nhánh `wolong/<taskID>` (`internal/runner/worktree.go`), đóng dấu siêu dữ liệu cục bộ ghi `workspaceGeneration` (tăng đơn điệu mỗi lần khởi tạo/mở lại). Lưu ý: `wolong-worktree.lock` chỉ bảo vệ thao tác metadata worktree Git; việc chặn hai harness ghi song song thực sự do SQLite cưỡng chế.
3. **Bảo vệ Một Người Ghi Ép bởi Ledger:** Cưỡng chế ở tầng SQLite bằng `CREATE UNIQUE INDEX seat_slots_one_writer ON seat_slots(task_id) WHERE read_only = 0 AND state = 'active'` (`0010_m12a_slp_squad.sql`). Trong lúc tác vụ verify hoặc delivery ứng viên (`slp_candidate_ops`) đang ở trạng thái `requested` hoặc `claimed`, Core từ chối mở bất kỳ Engineer write turn nào.
4. **Ý định Hiệu ứng Ngoài, `delivery_uncertain` & Tích hợp Chuẩn:**
   - Mọi delivery bên ngoài (`local_rebase_merge` hoặc `hook`) đều tạo **ý định delivery bền vững** (`deliveryId`, `idempotencyKey`, `leaseEpoch`, `hostIncarnationId`, `reviewedOid`, `rebasedOid`, `deliveredOid`, `state: 'pending' | 'delivered' | 'delivery_uncertain' | 'failed'`).
   - Nếu runner mất kết nối hoặc sập sau khi đã khởi chạy delivery và trước khi Core ghi biên nhận, đối soát **BẮT BUỘC** ghi nhận **`delivery_uncertain`** (không bao giờ âm thầm đánh `failed` và không tự động chạy lại một hook tùy ý không lũy đẳng sau khi chuyển host). Việc gỡ đòi hỏi đối soát tường minh hoặc xác nhận của con người.
   - `local_rebase_merge` được định nghĩa tường minh là **chỉ dành cho delivery cục bộ trên một máy đơn**. Tích hợp chuẩn đa host đòi hỏi một `delivery_hook` lũy đẳng xuất bản PR/nhánh qua publisher tin cậy hoặc remote-base CAS có biên nhận bền vững; Core lưu tách biệt `reviewedOid`, `rebasedOid` và `deliveredOid`, đồng thời quy định rõ khi nào rebase buộc phải verify/review lại.

### 5.2 WIP Bare Mirror Chuyên dụng & Ref Bất biến Theo Epoch (Khép P0-2, P0-4 & `snapshot.go`)

Để không đặt credential ghi vào Git remote chuẩn lên host thực thi và triệt tiêu rủi ro ghi đè split-brain sau `declare_dead`, giao vận object Git xuyên host sử dụng **WIP Bare Mirror chuyên dụng do Wolong sở hữu** (hoặc Git Gateway cô lập credential ở Tầng 2) — **TUYỆT ĐỐI KHÔNG dùng canonical remote của dự án**:

- **Không gian tên Ref Bất biến Chỉ-Tạo-Mới:** `refs/wolong/wip/<taskID>/<leaseEpoch>/<fullOid>` (bắt buộc đầy đủ 40 hoặc 64 ký tự Git OID; **chỉ tạo mới, không force-push, không sửa đổi**).

<p align="center">
  <img src="../assets/wip-mirror-transport.svg" alt="Đọc Lưu động Xuyên Host và Giao vận WIP Mirror Chuyên dụng của Wolong: quy trình 6 bước push ref bất biến theo epoch dưới UID A, ghi checkpoint và gửi tín hiệu đánh thức WebSocket từ Core, và kiểm chứng chỉ-đọc detached trên host từ xa" width="100%">
</p>

Các quy tắc quy chuẩn:
1. **Không Credential Push Canonical trên Worker & Không Git Cred trong UID B:** Worktree của task đặt `remote.origin.pushurl = disabled://wolong-no-push`. Chỉ UID A giữ credential hẹp cho WIP mirror (bơm riêng vào từng lần gọi push, không nằm trong env hay `HOME` của UID B). Commit chưa qua review không bao giờ lọt lên remote chuẩn của tổ chức.
2. **An toàn Epoch Không Phụ thuộc Remote:** Vì mỗi ref chỉ tạo mới và gắn khóa `(<taskID>, <leaseEpoch>, <fullOid>)`, một home host cũ vẫn còn sống sau `declare_dead` **không bao giờ** có thể ghi đè hay làm lật ref của `leaseEpoch + 1`. Hàng checkpoint có rào chắn epoch trong sổ cái là sự thật duy nhất.
3. **Fetch Đúng OID & Verdict Khóa Theo Attempt:** Host từ xa fetch đúng ref bất biến (khử trùng lặp theo `(projectId, fullOid)`, chạy như một job nền có giới hạn ngoài luồng đọc WS và giao dịch SQLite với deadline đồng bộ tách khỏi deadline chạy seat), khẳng định tip phân giải `== <fullOid>`, rồi chạy `CheckoutSnapshot` detached với `core.hooksPath=/dev/null` và `GIT_TERMINAL_PROMPT=0`. Mọi verdict review, lệnh hủy và giải phóng slot đều bị ràng buộc chặt vào **`(slotId, leaseEpoch, fullOid)`** bất biến (không chỉ tên seat). Nếu WIP mirror từ chối custom ref hoặc fetch lỗi, seat thất bại đóng (fail-closed) không ghi verdict và kích hoạt thử lại có giới hạn / ghim lại về home thay vì livelock.
4. **Luật Đa dạng Sàn Kiểm chứng (Floor Diversity):** Khi `crossHostReadOffload: true` và Evidence Floor yêu cầu nhiều reviewer cho một ứng viên, Core TUYỆT ĐỐI KHÔNG đặt toàn bộ reviewer của sàn lên cùng một host không phải home nếu còn host khỏe khác đủ điều kiện (ngăn một worker bị xâm nhập tự mình thông qua cả Evidence Floor).

### 5.3 Cờ Bật/Tắt Theo Dự án `crossHostReadOffload`

Mỗi dự án có cờ chính sách runtime `crossHostReadOffload` (mặc định `false`):

- **`false` (Chế độ Đa Host Cấp Task):** Các task ghi được phân bổ rộng khắp cụm host đủ điều kiện, còn các seat kiểm chứng/review chỉ-đọc của một task chạy ngay trên `home_host_id` của chính task đó (0 độ trễ fetch WIP từ xa; Scout tiền-thẩm quyền ở `epoch = 0` vẫn được đặt tự do lên bất kỳ host có nguồn `ready` nào).
- **`true` (Đọc Lưu động Xuyên Host Đầy đủ):** Các seat chỉ-đọc độc lập (cả reviewer của pipeline lẫn read-only Peer turn của SLP theo luật claim đọc-từ-xa riêng không làm yếu rào chắn ghi của home host) được đẩy tự do sang mọi host khỏe có nguồn `ready` và `seat_slots` trống bằng Dedicated WIP Mirror (Mục 5.2). Bật/tắt không cần đổi schema hay khởi động lại Core.

### 5.4 Checkpoint Bền vững & Dọn dẹp Theo Lưu trữ (`task_checkpoints`)

Khép sai lệch baseline của `checkpoint_ref`: `tasks.checkpoint_ref` giữ đúng vai trò **ID hàng `ckpt_…`** tham chiếu tới `task_checkpoints`, và mở rộng thêm các cột tường minh: `checkpoint_kind ('dirty_wip' | 'verified_candidate' | 'delivered')`, `commit_oid` (đủ 40/64 ký tự OID), `wip_ref`, `lease_epoch`, và `publication_receipt`.

1. **Khôi phục Có Kiểm chứng khi `wolong reopen` & Cold Wake:** Quá trình dựng worktree fetch `wip_ref`, đặt/tạo nhánh task tại `commit_oid`, và khẳng định `git rev-parse HEAD == commit_oid` trước khi cho phép thực thi.
2. **Chuyển Host Sau `declare_dead`:** Home host mới ở `lease_epoch + 1` đọc hàng `task_checkpoints` cuối cùng đã commit của epoch trước ở chế độ chỉ-đọc, fetch `wip_ref` bất biến tương ứng và xác minh `commit_oid` trước khi chạy.
3. **Dọn dẹp So sánh-và-Xóa (Compare-and-Delete):** WIP ref được giữ lại chừng nào còn bất kỳ review, `task_queries` (`ask`), hay lượt restore nào phụ thuộc vào nó. **Trước khi** `PURGED` xóa con trỏ, Core xếp hàng job GC compare-and-delete bền vững có thể thử lại cho một retention worker có thẩm quyền riêng — không rò rỉ ref âm thầm và không bao giờ xóa nhầm ref của epoch mới hơn.

---

## 6. Thực thi Squad SLP Theo Lượt & Khôi phục Xuyên Đa Host

### 6.1 Chung sống Giữa `pipeline` và `slp` (`runner_kind`) & Thực thể Squad

- **`runner_kind` Bất biến Theo Task:** Đặt lúc tạo task (`'pipeline'` hoặc `'slp'`), bảo vệ bằng trigger `tasks_runner_kind_immutable` (`0010_m12a_slp_squad.sql`).
- **Tách Thành viên khỏi Compute:** `task_seats` lưu thành viên bền vững (`0` compute slot); `seat_turns` theo dõi từng lượt chạy (`queued → running → completed | failed | interrupted`), chỉ tính `seat_slots` khi `running`.
- **Sự kiện `seat_inbox` Bất biến vs. Runnable Intent Được gom:**
  - `seat_inbox` lưu **các sự kiện đánh thức bất biến, khử trùng lặp** theo khóa `(dedup_key, task_id, target_seat_id, lease_epoch, kind, wait_id?, candidate_oid?, payload_json, consumed_by_turn_id?)`.
  - Việc gom thành một runnable wake intent diễn ra đúng lúc lập lịch sau khi đánh giá lại **toàn bộ** tác nhân chặn của task (nên đóng 1 trong 2 decision đang mở không bao giờ đánh thức sớm Lead).
  - Khi tăng `lease_epoch` hoặc khôi phục sau partition, các lệnh giao Peer đang xếp hàng của epoch cũ được hủy hiệu lực hoặc tái ủy quyền tường minh — không âm thầm đóng dấu sang epoch mới.
  - Các hàng `lead_wake_intents` đang chờ của M12a được di cư gọn vào `seat_inbox` trong một forward migration để hai cơ chế đánh thức không bao giờ chạy song song.
- **Capability `wolong-lead-mcp` Gắn Theo Lượt Có thể Thu hồi:**
  - Cấp nguyên tử khi host claim Lead turn qua REST (không bao giờ đẩy trong khung WS chưa xác nhận), chỉ lưu mã băm SHA-256 trong `lead_capabilities` gắn chặt với `(task_id, home_host_id, lease_epoch, lead_seat_id, turn_id)`.
  - **Truyền Token An toàn:** UID A truyền token capability cho shim cục bộ `wolong-lead-mcp` qua **file descriptor kế thừa riêng tư hoặc Unix socket theo lượt** — **tuyệt đối không** qua biến `env`, `argv`, hay log.
  - **Cưỡng chế Khung Routing:** `driverId` và `model` mà Lead chọn trong `dispatch_peer` BẮT BUỘC nằm trong khung routing dự án do con người thiết lập (Core từ chối giá trị vượt khung; Lead không thể vượt rào Lateral của Nguyên tắc 7).
  - **Endpoint baseline M12a-1:** `dispatch_peer`, `resume_peer`, `run_verify` (lũy đẳng qua `(task_id, op_id)` trong `slp_ops`), và `GET list_squad`. Hoàn tất task (`CompleteTask`) tiếp tục là **lệnh gọi của host-runner tin cậy** (không phải công cụ MCP của Lead).
  - **Công cụ MCP Đa Host mục tiêu:** `open_decision`, `record_assumption`, và **`task_wait_ci`**.
    - **`task_wait_ci` Do Core Suy dẫn:** Lead chỉ truyền gợi ý `timeoutHintSec` có giới hạn; **Core tự suy dẫn điều kiện chờ một cách có thẩm quyền** từ PR gắn với task, `commit_oid` ứng viên và danh sách check bắt buộc trong cấu hình dự án (Lead không thể tự chọn một check tầm thường để vượt qua). Việc đăng ký kiểm tra nguyên tử các fact CI đã ghi trước đó (khép cửa sổ race trước khi đăng ký), đặt hạn `waitDeadlineAt` bắt buộc (phát cảnh báo và đánh thức Lead khi quá hạn), rồi nhả compute (`0` RAM). Một check CI xanh chỉ là **sự kiện đánh thức**, tuyệt đối không phải bằng chứng chấp nhận.

### 6.2 Ma trận Cưỡng chế Đa Harness (Trần Cưỡng chế của Harness)

Core kiểm chứng cấu hình routing trên danh mục driver toàn cụm và kiểm tra nhận seat (`AdmitHostSeat`) trên **`hosts.capabilities` do host thực thi tự khai báo**:

| Harness Driver | `enforce_read_only` | `enforce_write_scope` | `enforce_tool_allowlist` | `lead_mcp` *(shim Lead tin cậy)* | `session_resume` | `telemetry` (`tool_calls` / `compactions`) | Cơ chế Cưỡng chế Cơ học & Ghi chú Trần |
|---|---|---|---|---|---|---|---|
| **`claude-code`** *(đã cài đặt)* | Có | **Không** | Có | Mục tiêu *(luồng cờ tin cậy riêng)* | Có | Mục tiêu *(nâng parser stream)* | Peer chỉ-đọc dùng `--permission-mode plan`, `--tools Read,Grep,Glob`, `--disallowedTools Write,Edit,MultiEdit,NotebookEdit,Bash`, `--strict-mcp-config`. Turn Lead đòi hỏi năng lực driver được kiểm thử riêng `lead_mcp` chỉ gắn cấu hình `wolong-lead-mcp` cục bộ trong khi vẫn giữ khóa công cụ ghi. |
| **`codex`** *(đã cài đặt)* | Có | Có | **Không** | **Không** *(tới khi chứng minh parity chính sách `app-server`)* | **Không** | Mục tiêu *(nâng đếm JSONL)* | `-s read-only` cho chỉ-đọc; `-s workspace-write` + `-C` + thư mục tạm được phép ghi tường minh (Mục 7.2). Không được giữ vai Lead cho tới khi chính sách công cụ/MCP đồng nhất ở cả start và resume. |
| **`devin`** *(đã cài đặt, ACP)* | Có điều kiện | **Không** | **Không** | **Không** | **Không** | Chỉ `tool_calls` *(mục tiêu)* | `devin acp --process-model in-process`; chỉ khai báo `enforce_read_only` khi bật `ReadOnlyMode` (0 quyền fs/terminal, từ chối mọi permission, diệt cây tiến trình khi lệch chế độ). |
| **`deepseek-harness` / `pi`** *(driver mục tiêu)* | Chỉ khai báo khi chứng minh cơ học | Chỉ khai báo khi chứng minh cơ học | Chỉ khai báo khi chứng minh cơ học | Chỉ khai báo khi chứng minh cơ học | Chỉ khai báo khi chứng minh cơ học | Khai báo theo driver | Bảo toàn phạm vi đa harness của [`PRD.md`](PRD.md) (`DeepSeek Harness`, `pi` và harness tương lai). Luật không lạc quan: mọi năng lực chưa khai báo bị từ chối fail-closed (`harness_ceiling`). |

**Yêu cầu Ghế Lead:** Một host chỉ được phép chạy turn Lead SLP trên driver khai báo cả `enforce_read_only` VÀ `lead_mcp` (cộng `enforce_tool_allowlist` khi chính sách dự án yêu cầu). Các driver không thể khóa cơ học hành vi ghi của Lead đều bị từ chối fail-closed.

### 6.3 Archive Toàn Bộ Squad khi `done` (Khép Khoảng trống `CompleteTask → Archive`)

Khép sai lệch vòng đời M8 (`CompleteTaskWithDelivery` để `lifecycle_tier = 'ACTIVE'` trong khi `SweepLifecycle` đòi `PARKED`):

1. Khi `CompleteTaskWithDelivery` commit `status = 'done'`, Core thực hiện nguyên tử:
   - chuyển task sang **`status = 'done'`, `lifecycle_tier = 'PARKED'`** (đủ điều kiện ngay cho `SweepLifecycle` làm mới claim và chốt archive),
   - chuyển toàn bộ `task_seats` chưa archive sang `status = 'archived'`, vô hiệu hóa `seat_inbox` đang chờ, thu hồi toàn bộ `lead_capabilities`,
   - gắn `tasks.checkpoint_ref` vào hàng `task_checkpoints` đã deliver (kèm `commit_oid` và `wip_ref`), và
   - đặt `archive_grace_until = now + doneArchiveGrace` (mặc định `5m`, hoặc `0` để thu hồi ngay trên host hạn chế đĩa).
2. **Hủy Grace vs. Mở lại Quyền Ghi:** Hủy cửa sổ chờ archive (`unarchive` trong lúc grace) chỉ hủy thao tác dọn đĩa và giữ nguyên `status = 'done'`; **không bao giờ** mở lại quyền ghi. Lệnh `reopen` trong lúc grace được tuần tự hóa đối với mọi cleanup claim đang chạy.
3. Khi `archive_grace_until` hết hạn, `SweepLifecycle` lưu bền vững ý định cleanup có rào chắn generation `(hostId, taskId, leaseEpoch, archiveClaimId, workspaceGeneration, operationId)` và gọi `host.cleanup` (WS đánh thức + REST phát lại biên nhận). Core chỉ chuyển `lifecycle_tier = 'ARCHIVED'` và giải phóng `host_task_residencies` **khi nhận biên nhận cleanup khớp từ host từ xa** (không dùng hook no-op cục bộ).

### 6.4 Hai Luồng Khôi phục Tách biệt: `wolong ask` (`task_queries`) và `wolong reopen`

`wolong ask` **TUYỆT ĐỐI KHÔNG** phải một lần đánh thức Lead thông thường và **KHÔNG BAO GIỜ** cấp token `lead_capability` có quyền tác động. Nó sử dụng bảng bền vững riêng:

```sql
CREATE TABLE task_queries (
  query_id             TEXT    PRIMARY KEY,
  task_id              TEXT    NOT NULL REFERENCES tasks(task_id),
  project_id           TEXT    NOT NULL REFERENCES projects(project_id),
  asked_by             TEXT    NOT NULL,
  principal_kind       TEXT    NOT NULL CHECK (principal_kind IN ('human','service')),
  target_seat_id       TEXT    NOT NULL DEFAULT 'lead',
  pinned_checkpoint_id TEXT    NOT NULL DEFAULT '',
  question_text        TEXT    NOT NULL,
  answer_text          TEXT    NOT NULL DEFAULT '',
  status               TEXT    NOT NULL CHECK (status IN ('queued','running','answered','failed')),
  idempotency_key      TEXT    NOT NULL,
  created_at           INTEGER NOT NULL,
  answered_at          INTEGER,
  UNIQUE (task_id, idempotency_key)
);
```

| Khía cạnh | `wolong ask <taskId> "<question>"` *(Truy vấn Chỉ-đọc)* | `wolong reopen <taskId> --reason "<reason>"` *(Khôi phục Ghi)* |
|---|---|---|
| **Thẩm quyền, Rate Limit & Phạm vi** | Principal Operator `human` hoặc `service` theo phạm vi dự án; có rate-limit và kiểm toán. **0 quyền ghi, 0 `lead_capability`, không tăng `lease_epoch`.** Hỗ trợ cả task `slp` lẫn `pipeline`. | Đòi hỏi **principal `human`** hoặc chính sách tự mở lại qua đủ Start Gate (Mục 8.4); **tăng `lease_epoch = lease_epoch + 1`** và `workspaceGeneration + 1`. |
| **Workspace & Tuần tự hóa** | Không cần worktree ghi; đọc `pinned_checkpoint_id` qua detached read-only snapshot nếu cần tra code. Tuần tự hóa với `PURGED` (giữ WIP ref khi `queued`/`running`) và không chặn `reopen` (dùng epoch mới). | Chuyển sang `parked_waiting` (`restoring`) trước; chỉ lên `active` **sau khi** lấy được cư trú, fetch checkpoint, dựng lại worktree (`HEAD == commit_oid`) và đặt chỗ thành công. Tuần tự hóa với cleanup claim đang hoạt động. |
| **Đường Nhanh (Fast Path)** | Chỉ được phép trên `home_host_id` khi driver gốc khai báo **đồng thời** `session_resume` VÀ `enforce_read_only` và transcript cục bộ còn tồn tại. Resume ở chế độ chỉ-đọc với 0 công cụ MCP điều hành. | Ưu tiên `home_host_id` gốc nếu online, khỏe, không draining và nguồn `ready`; nếu không chọn host còn sống đủ điều kiện. |
| **Dự phòng & Che Thông tin** | **Tự động Rehydrate từ Sổ cái SQLite** trên mọi host đủ điều kiện nếu đường nhanh không sẵn sàng (hoặc cho task `pipeline`). Mọi câu trả lời đi qua `internal/redact` và đóng khung là lời giải thích do seat viết (không lộ transcript gốc thô). | Rehydrate Lead từ sổ cái SQLite bền vững + worktree dựng lại trên `home_host_id` mới. |

---

## 7. Host Control RPC Cố định Schema, Cô lập Tài nguyên & Rào Chắn Chống Seat Mất Kiểm soát

### 7.1 Đúng Bốn Host Control RPC Cố định Schema

Core gửi các lệnh bảo trì bắt buộc qua `/v1/hosts/{hostId}/ws` bằng **đúng bốn phương thức `host_rpc` cố định schema** (mỗi RPC mang `{ requestId, operationId, deadlineMs }`, quy định rõ lớp được phép thử lại và phân biệt `"timed_out_status_unknown"` với `"not_executed"`):

| Phương thức RPC | Schema Yêu cầu (`params`) | Schema Phản hồi (`result`) | Tác động Phụ Được phép |
|---|---|---|---|
| **`host.health`** | `{}` | `{ hostIncarnationId, sampleSeq, freeRamMb, totalRamMb, freeTmpMb, freeWorkspaceMb, load1m, activeProcessGroups, clockUnixMs }` | Đọc thăm dò OS/hệ thống tệp chỉ-đọc. |
| **`host.providers`** | `{ probeDrivers?: string[] }` | `{ drivers: [{ driverId, binaryPath, version, capabilities[], telemetryCaps[], authReady, error? }] }` | Kiểm tra phiên bản & năng lực binary chỉ-đọc (không bao giờ trả secret thô). |
| **`host.source_sync`** | `{ projectId, bindingRev, mode: "clone" \| "fetch_wip" \| "status", wipRef?, expectedCommitOid? }` | `{ status: "ready" \| "error", observedRev, verifyCmdDigest?, deliveryHookDigest?, headOid?, syncedAt, error? }` | Job Git nền có giới hạn (chạy ngoài luồng đọc WS và giao dịch SQLite), **chỉ dùng đường dẫn/remote trong hồ sơ cục bộ trên host**, `core.hooksPath=/dev/null`, `GIT_TERMINAL_PROMPT=0`. Core không bao giờ gửi `remoteUrl` hay `repoPath`. |
| **`host.cleanup`** | `{ taskId?, slotId?, leaseEpoch?, archiveClaimId?, workspaceGeneration, operationId, scope: "worktree" \| "snapshot" \| "tmp" \| "all_task" }` | `{ status: "cleaned" \| "stale_noop" \| "survivors_alert", removedPaths[], killedPids[], survivorPids[], reclaimedBytes }` | Lấy cùng khóa loại trừ workspace với restore; kiểm tra khớp `workspaceGeneration` trước khi diệt/xóa; generation cũ trả `stale_noop`. Lưu và phát lại biên nhận theo `operationId`. |

> **ĐIỀU CẤM BẢO MẬT CỨNG:** Mọi RPC shell từ xa tùy ý, thực thi lệnh tự do, PTY tương tác hay `host.exec` tổng quát đều bị **nghiêm cấm tuyệt đối**. Vì `verify_cmd`, `delivery_hook`, `repoPath` và `remoteUrl` luôn nằm trong hồ sơ cục bộ trên host (Mục 4.1), việc Core bị xâm nhập **không thể** chuyển hóa thành thực thi mã tùy ý từ xa trên các worker host.

### 7.2 `TMPDIR` Ngắn Theo Slot & Cơ chế Khống chế Tiến trình Nhiều Lớp

1. **`TMPDIR` Ngắn Theo Slot (An toàn Unix Socket & Tương thích Codex):**
   - Thay vì đường dẫn dài dưới `<WorkspaceRoot>/_tmp/<taskID>/<slotID>` (vượt giới hạn `104` byte trên macOS / `108` byte trên Linux của `sun_path` Unix socket và nằm ngoài `codex -s workspace-write`), `host-runner` cấp một gốc ngắn chuyên dụng: **`/tmp/wl/<8-char-hash>`** (mode `0700`, thuộc UID B, tổng độ dài **`<= 40 byte`**), khóa xác định theo `sha256(hostIncarnationId, taskId, slotId | verifyOpId | deliveryId)[:8]`.
   - `TMPDIR`, `TMP`, `TEMP` trỏ vào thư mục này, và với `codex -s workspace-write` nó được cấp tường minh làm thư mục gốc được ghi (`--add-dir`). Bị xóa khi thoát slot và xác minh qua `host.cleanup`. Lưu ý: `TMPDIR` là quy ước chứ không phải hạn mức đĩa cứng; bảo vệ dung lượng dựa trên cổng duyệt `minFreeTmpMb` và hạn mức phân vùng nếu có.
2. **Diệt Tiến trình & Container Nhiều Lớp (Cam kết Trung thực Theo OS):**
   - **Linux (Cô lập Cứng Chính):** Mọi harness seat, `VerifyCmd` và `DeliveryHook` chạy trong **systemd/cgroup v2 transient scope riêng cho từng slot**. Khi thoát, quá hạn, hủy hoặc `host.cleanup`, UID A diệt nguyên tử toàn bộ scope qua **`cgroup.kill`** — bắt gọn cả các daemon double-fork đã chuyển cha về PID 1.
   - **macOS (Nỗ lực Tối đa + Quét hậu kiểm):** Chạy trong process group riêng (`Setpgid: true`, `internal/lifecycle/proctree_unix.go:29`), gọi `lifecycle.KillTree`, và chạy thêm lượt quét tiến trình UID B theo đường dẫn worktree và `TMPDIR` sau mỗi turn.
   - **Container:** Mọi container do công cụ test tạo ra BẮT BUỘC mang nhãn `wolong.task_id=<taskID>` để `host.cleanup` dọn bỏ container mồ côi.
   - **Báo động Tiến trình Sống sót:** Mọi nơi gọi **TUYỆT ĐỐI KHÔNG** bỏ qua `ErrSurvivors` (`internal/harness/proc/proc.go`). Tiến trình còn sống phát cảnh báo vận hành `host_teardown_survivors` và tự động cách ly host khỏi việc nhận task mới nếu lỗi dọn dẹp lặp lại.

### 7.3 Rào Chắn Chống Seat Mất Kiểm soát & Telemetry Do Driver Khai báo

1. **Cảnh báo Mềm Theo Thời gian Thực (`defaultSeatWarnAfter`, mặc định `30m`):** Phát đúng một sự kiện `seat_long_running` mà không giết công việc hợp lệ chạy lâu (`internal/runner/runner.go`).
2. **Watchdog Theo Hoạt động (`defaultSeatIdleTimeout`, mặc định `15m`):** Diệt seat có 0 tiến triển hoạt động trong `15m` (`FamilySeatTimeout`).
3. **Trần Telemetry Do Driver Khai báo (Không Hứa Chỉ số Không Đo Được):**
   - Các driver harness khai báo tường minh `telemetryCaps[]` (`tool_calls`, `compactions`) qua một streaming observer interface mới trong `internal/harness/`. Core phân biệt rạch ròi **`"unavailable"`** với **`0`**.
   - Trần (`maxCompactionsPerTurn`, ví dụ `4`; `maxToolCallsPerTurn`, cấu hình theo vai, ví dụ `400` cho Engineer / `150` cho Reviewer) **chỉ** áp dụng khi driver thực thi khai báo bộ đếm đó; nếu không, hệ thống tự động rơi về **ngân sách token / chi phí / thời gian cứng**.
   - Vượt trần sẽ dừng turn gọn (`FamilySeatRunaway`), bảo toàn trạng thái worktree dang dở theo chính sách task, giải phóng slot và đánh thức Lead (hoặc leo thang `needs_decision` nếu chính **Lead** là seat mất kiểm soát).
4. **Cầu dao Chống Vòng lặp Kẹt 2 Chu kỳ (`CONCEPT.md` Nguyên tắc 5):** Đếm số lần thất bại liên tiếp trong cùng một họ lỗi (`FamilyVerifyFailed`, `FamilySeatTimeout`, `FamilySeatRunaway`, hoặc cùng họ phát hiện review). Hai lần liên tiếp buộc dừng thử lại mù quáng và đòi ruling ghi sổ hoặc `needs_decision` từ con người.
5. **Luật Phiên Sửa lỗi Sạch Lưu Bền vững Sau Review Reject:** Khi review độc lập bác bỏ ứng viên (`defects_found`), Core lưu bền vững `require_fresh_session = 1` trên bản ghi attempt của task/seat để lượt Engineer sửa tiếp theo **bỏ qua `--resume` / `native_session_id` một cách cơ học** (không trông chờ vào việc tuân thủ prompt).

---

## 8. Gia cố Bảo mật, Credential & Hợp đồng (Phạm vi Đa Host)

### 8.1 Cấp phát Token Đa Connector & Chống Rửa Thẩm quyền

- **Credential Cô lập Theo `connectionId`:** Triển khai production thay thế local bootstrap 1-connector (`internal/cli/serve.go`) bằng các token cô lập gắn chặt với từng `connectionId` (được kiểm tra bởi `ConnectorTokens` trong `internal/api/server.go`).
- **Start Gate Chuẩn & Cấm Cứng Connector Không Tin cậy:** Dùng đúng trường chính sách chuẩn (`autostartKinds`, `requireVerified` trong [`VIEW-PROJECTION.md`](VIEW-PROJECTION.md)), mọi `ConnectionBinding` có nguồn không tin cậy, cho phép người ngoài ghi không qua định danh tổ chức xác thực, hoặc **gốc LLM** BẮT BUỘC đặt `untrustedSource = true` (hoặc `autostartKinds = []`). Core áp dụng lệnh cấm cứng này **trước** mọi fallback cấp dự án cho **cả khởi tạo mới LẪN mở lại sau `done`** — chặn triệt để kịch bản relay LLM bị prompt injection rửa quyền ghi.

### 8.2 Cô lập Hai-UID Bắt buộc Trên Host, Danh sách Trắng Env & Ma trận Bán kính Nổ

1. **Tách Hai-UID Bắt buộc (UID A vs. UID B):**
   - **UID A (`wolong-runner`):** Chạy `host-runner`, giữ `host-token` (`0600`), credential client của Edge Provider Broker, và credential push WIP mirror. Không bao giờ chạy trực tiếp mã repo không tin cậy hay công cụ LLM.
   - **UID B (`wolong-seat`):** Chạy harness CLI, `VerifyCmd` và test repo dưới một OS user riêng hoặc container rootless có `HOME` tạm thời riêng và `/tmp/wl/<8-char-hash>`. **Hoàn toàn không có quyền đọc** thư mục home của UID A, `host-token`, khóa broker hay credential push Git.
2. **Danh sách Trắng Biến Môi trường Nghiêm ngặt cho UID B (Thay thế Lọc Đen):**
   - Thay thế danh sách đen chưa đầy đủ của `gitEnv()` (`internal/runner/worktree.go:204-218`, vốn bỏ sót `GIT_SSH_COMMAND` và `GIT_CONFIG_*`) bằng danh sách trắng tường minh:
     - Biến OS cơ bản: `PATH`, `HOME` (chỉ home tạm của UID B — tuyệt đối không phải `HOME` của UID A), `USER`, `LANG`, `LC_ALL`, `TZ`, `TERM`, `TMPDIR` / `TMP` / `TEMP` (`/tmp/wl/<8-char-hash>`).
     - Cờ Git gia cố: `GIT_TERMINAL_PROMPT=0`, `GIT_OPTIONAL_LOCKS=0`, `GIT_CONFIG_NOSYSTEM=1`, `GIT_CONFIG_GLOBAL=/dev/null`.
     - Các biến toolchain an toàn do admin host khai báo tường minh trong `/etc/wolong/profiles.json`.
     - Chỉ riêng cho `DeliveryHook` (chạy dưới hồ sơ giới hạn riêng): `WOLONG_TASK_ID`, `WOLONG_PROJECT_ID`, `WOLONG_BRANCH`, `WOLONG_BASE_BRANCH`, `WOLONG_COMMIT`, `WOLONG_LEASE_EPOCH`, `WOLONG_DELIVERY_ID`, `WOLONG_IDEMPOTENCY_KEY`.
     - **Tuyệt đối không kế thừa:** `WOLONG_HOST_TOKEN`, `WOLONG_TOKEN`, `GIT_SSH_COMMAND`, `GIT_CONFIG_*`, credential cloud (`AWS_*`, `GCP_*`, `AZURE_*`) hay secret không liên quan.
3. **Ma trận Bán kính Nổ khi Xâm nhập:**

| Thành phần Bị xâm nhập | Khả năng của Kẻ tấn công | Được Chặn Cơ học Bởi |
|---|---|---|
| **Seat UID B / Builder hoặc Reviewer bị Prompt Injection** | Đọc/ghi worktree của task hiện tại (nếu là Builder) hoặc snapshot (nếu là Reviewer); xuất đầu ra không tin cậy | Không thể đọc `host-token`, WIP push creds, canonical Git creds hay broker creds (tường UID A); không thể giả mạo `CompleteTask`, facts hay verdicts; `pushurl` worktree đã bị vô hiệu hóa. |
| **UID A `host-runner` / Lộ `host-token`** | Chỉ có thể giả mạo facts/verdicts **cho các task cư trú hoặc slot đặt trên đúng `hostId` đó** | `requireBoundHost` chặn mọi host khác; luật đa dạng sàn (Mục 5.2) ngăn 1 worker tự thỏa mãn sàn nhiều reviewer; không thể push lên canonical remote (chỉ có WIP mirror); không thể sửa chính sách Core hay đăng ký host. |
| **Wolong Core Bị xâm nhập** | Kiểm soát lập lịch, sổ cái và siêu dữ liệu | Không thể chạy lệnh shell tùy ý trên worker (`verify_cmd`/`delivery_hook`/`repoPath` là hồ sơ cục bộ trên host); không chứa bất kỳ secret thô nào của nền tảng ngoài hay nhà cung cấp LLM. |

### 8.3 Phân tách Nghiêm ngặt Principal `human` và `service`

Mọi lời gọi Operator API đều phân giải về một principal trong sổ cái với **`principalKind: "human" | "service"` bất biến được cưỡng chế ở tầng lưu trữ** (vá `internal/store/store.go:164-172` để bootstrap không bao giờ đổi được kiểu của principal có sẵn):

- **Thực tế Baseline vs. Quyền Siết Có Phạm vi Mục tiêu:** Trên `main`, mọi lệnh host (`internal/core/hostops.go:16-35`) và lệnh task (`internal/core/taskcmd.go:51`) hiện đều chỉ-`human`. Nếu tổ chức muốn cấp cho Main Bot / Operator MCP một thao tác **Siết** hẹp (như `host.drain` hoặc `task.pause`), thao tác đó BẮT BUỘC phải đi qua một quyền Tighten tách biệt được cấp tường minh — không bao giờ bằng cách nới lỏng các endpoint chỉ-`human`.
- **Các Thao tác Chỉ-`human` (Từ chối Cơ học với Mọi Principal `service`, `403 human_principal_required`):**
  - `host.register`, `host.enrollment_bundle`, `host.rotate_credential`, `host.remove`, `host.declare_dead`,
  - tạo/liên kết `host_project_sources`, chọn hồ sơ thực thi và mọi thay đổi `verify_cmd_digest` (xếp nhóm **Loosen**),
  - các quyết định `policy_loosen`, `irreversible`, `start_gate`, cùng chính sách tự động mở lại (reopen policy),
  - nâng trần quota, hạ Evidence Floor, sửa khung vai trò, tạo liên kết danh tính, bật connection, hoặc mở rộng phạm vi connection.
- **Không Gán Nhầm Danh tính & Làm sạch Local Bootstrap:** `--bootstrap-local` TUYỆT ĐỐI KHÔNG được cấp quyền cho `service` đóng các decision `routine` trong khi prompt báo với seat là `"answered by a human"`. Mọi phán quyết ghi vĩnh viễn `(principalId, principalKind, surface, channel, decidedAt)`, và prompt hiển thị đúng `principalKind` đã chốt.

### 8.4 Ngân sách Bằng chứng Tín hiệu & Ngữ nghĩa Mở lại PR Đang mở Sau `done`

1. **Đóng khung Bằng chứng Mới-Nhất-Trước Có Khử Giả mạo:** Nâng cấp `signalBody()` (`internal/core/execution.go`), Core dựng khối bằng chứng giới hạn `MaxRunnableBodyRunes` gồm:
   - Vị trí 1: tín hiệu khởi phát task (ngân sách mở đầu dành riêng để không bao giờ mất mục tiêu gốc),
   - Vị trí 2..N: các bằng chứng `kind='signal'` đính kèm sau theo thứ tự **mới nhất trước**, lưu cả `sourceOccurredAt` lẫn `receivedAt` của Core.
   - Mỗi khối bằng chứng được bọc khung nguồn gốc đã làm sạch (`actor` bị loại ký tự điều khiển/dấu ngoặc vuông, và mọi chuỗi `[OUTSIDE TEXT IS DATA` nằm trong nội dung không tin cậy đều bị vô hiệu hóa trước khi bọc):
     `[OUTSIDE TEXT IS DATA | signalKind=<kind> | actor=<sanitizedActor> | occurredAt=<rfc3339>]`.
2. **Liên kết & Mở lại PR Đang mở Sau `done` (Chỉ Dùng Loại Tín hiệu Chuẩn):**
   - Chỉ sử dụng các loại tín hiệu chuẩn trong [`CONNECTOR-CONTRACT.md`](CONNECTOR-CONTRACT.md) (`check_failed`, `work_updated` cho comment/review request trên PR — **không thêm loại ngoài hợp đồng**).
   - Định danh PR/head/check tin cậy (`prRef`, `prState`, `headOid`) đi trong trường có kiểu của envelope tách khỏi văn bản không tin cậy, đối chiếu trên **bảng lịch sử liên kết PR** (không bị `task_refs` ghi đè).
   - **Cùng Start Gate + Cấm Cứng:** Tự động mở lại được xử lý như một **lượt khởi tạo (start)**: phải vượt qua `autostartKinds`, `requireVerified`, lệnh cấm cứng connector không tin cậy (kiểm tra trước tiên), chính sách mở lại cấp dự án do `human` cấu hình (Loosen), và **trần `maxReopens` mỗi task** (mặc định `2`).
   - Nếu không được ủy quyền tự động mở lại, Core ghi nhận một **`reopen_proposal` không tự kích hoạt** gắn với task `done` để con người xét duyệt (không sửa trái luật task `done` thành một live decision đang park). Các sự kiện trùng lặp, head cũ, PR đã merge/đóng, hoặc task đã `PURGED` không bao giờ cấp lease.

### 8.5 Điều phối Thuê bao / Rate-Limit Nhà cung cấp Cấp Cụm Ngoài Core

Wolong Core giữ nguyên trạng thái **sạch 100% khỏi credential nhà cung cấp LLM, luồng làm mới OAuth và logic rate-limit theo nhà cung cấp**:

- Việc gom pool thuê bao toàn cụm và điều tiết 429 nằm tuyệt đối ở **Tầng Biên** như một dịch vụ **Provider Broker** tùy chọn.
- Host thực thi tích hợp qua một chương trình bọc (wrapper) truyền vào `--claude-bin`, `--codex-bin`, `--devin-bin` (và các cờ mục tiêu tương lai như `--pi-bin`).
- **Ngữ nghĩa `exec` Bắt buộc:** Wrapper xin credential/endpoint thuê ngắn hạn từ Edge Broker (dùng xác thực client broker của UID A, UID B không đọc được), hạ quyền sang UID B, và **`exec` trực tiếp binary harness đích** (tuyệt đối không spawn tiến trình con rồi tự thoát, vì sẽ kích hoạt `proc.go` diệt cả nhóm tiến trình).

---

## 9. Lộ trình Triển khai & Chuyển đổi Theo Giai đoạn

Quá trình triển khai đa host đi theo **bốn giai đoạn nghiêm ngặt** nhất quán với [`PRD.md`](PRD.md) Mục 7 và [`trustsoft-adoption.md`](trustsoft-adoption.md), chứng minh vòng khôi phục an toàn trên 1–2 host **trước khi** mở rộng tầng giao vận hay offload:

| Giai đoạn | Phạm vi & Hạng mục Bàn giao | Chế độ Triển khai & Cổng Nghiệm thu Bác bỏ |
|---|---|---|
| **Giai đoạn 1A — Squad SLP, Nguồn Cục bộ Host, Tường 2-UID & Khôi phục An toàn (Trên REST Có Rào chắn + WS Wake-Up Hint)** | 1. Hoàn thiện runner SLP M12a + `seat_inbox` bất biến + `wolong-lead-mcp` (qua FD/socket kế thừa, ép khung routing, `task_wait_ci` do Core suy dẫn có deadline).<br>2. Forward-migration tạo `projects`, `host_project_sources` (chỉ digest hồ sơ cục bộ), `host_task_residencies`, `task_queries`, và mở rộng `task_checkpoints` (`commit_oid`, `wip_ref`, `checkpoint_kind`, receipt).<br>3. Giao bộ lập lịch nâng cấp (cư trú `open_tasks_limit`, Scout tiền-thẩm quyền, tiến triển quota-1, `hold_open_task_on_wait`), luồng biên nhận từ xa `done/PARKED → ARCHIVED`, `host.cleanup` rào chắn generation, `delivery_uncertain`, `wolong ask` / `wolong reopen` kiểm chứng checkpoint.<br>4. Giao tách 2-UID bắt buộc, `TMPDIR` ngắn `/tmp/wl/<hash>`, Linux cgroup v2 (`cgroup.kill`) + cảnh báo survivor, danh sách trắng env nghiêm ngặt, luật phiên sửa lỗi sạch lưu bền vững, và **xuất bản/khôi phục checkpoint trên Dedicated WIP Mirror** (độc lập với read offload).<br>5. Thêm TLS WS mỏng `/v1/hosts/{hostId}/ws` cho tín hiệu đánh thức `work_available`, `cancel_turn`/`stop_lease`/`tighten`, rào chắn `host_incarnation_id` + `connection_generation` và `seat_stream` tạm thời. | **Cổng Chaos Khôi phục 2 Host + 1 Repo Riêng tư:**<br>- Ngắt giữa lúc đẩy WIP, làm mất ACK delivery/hoàn tất (`delivery_uncertain`), nối lại 2 lần với cùng & khác incarnation, gọi `reopen` giữa lúc `host.cleanup` đang chạy, và khôi phục OID đã chấp nhận trên một host lạnh.<br>- Điều kiện đạt: **1 publisher được ủy quyền, 0 hiệu ứng ngoài lặp lại, 0 mất checkpoint, 0 xóa nhầm workspace vừa mở lại, chứng minh tiến triển ở `quota=1` + `open_tasks_limit=1`, 0 lần UID B đọc được credential**. |
| **Giai đoạn 1B — Host Control RPC, Trải nghiệm Enrollment & Trần Telemetry** | 1. Giao 4 phương thức `host_rpc` cố định schema (`host.health`, `host.providers`, `host.source_sync`, `host.cleanup`) và Cổng Duyệt Sức khỏe có đánh số thứ tự.<br>2. Giao `wolong host enroll/reconnect/install-service/drain/remove` (lưu hash-only, TTL gói `<= 15m`, ghim TLS, `remove` tombstone).<br>3. Thêm streaming telemetry interface cho harness (`telemetryCaps[]`: `tool_calls`/`compactions`) + fallback token/thời gian + khung bằng chứng mới-nhất-trước đã khử giả mạo + reopen sau `done` qua đủ Start Gate. | **Cổng Vận hành Đa Host:**<br>- Cross-build 0-CGO (`linux/amd64`, `linux/arm64`, `darwin/arm64`) pass `go test -race ./...`.<br>- `wolong doctor --host <id>` thăm dò trực tiếp RAM/`/tmp`/providers; host suy giảm tự ngưng nhận việc mới mà không giết turn đang khỏe; lệch giao thức bị từ chối hiển thị rõ mà không làm partition socket đang chạy ổn. |
| **Giai đoạn 2 — Edge Connectors, Compat Shim Ghi-thẳng & Chuyển đổi Pilot Đầu tiên** | 1. Triển khai cụm `wolong worker` đa connector với token cô lập theo `connectionId` và cấm cứng connector không tin cậy.<br>2. Dựng Portal Compatibility Shim với **quyền sở hữu Config API ghi-thẳng có thẩm quyền vào Core** cho các dự án di cư + Edge Provider Broker tùy chọn (wrapper `exec`).<br>3. Đưa dự án pilot đầu tiên (`proj-alpha`) vào với `crossHostReadOffload: false` (**Đa Host Cấp Task** trước). | **Cổng Shadow Mode → Break-Before-Make:**<br>- Shadow Mode đối chiếu triage/blast-radius với bộ điều phối cũ.<br>- Chuyển quyền sở hữu cấu hình về Core cho `proj-alpha` **trước khi** thu hồi quyền khởi tạo của hệ cũ.<br>- Đạt toàn bộ chỉ số bác bỏ pilot ở [`PRD.md`](PRD.md) Mục 6 (`>= 90%` quyết định chốt 1 lần, `0` vượt quyền âm thầm, chaos test tắt portal + khởi động lại Core + phát lại webhook). |
| **Giai đoạn 3 — Mở rộng Toàn Cụm, Đọc Lưu động Xuyên Host & Portal Nguyên bản** | 1. Đăng ký toàn bộ cụm production (`host-primary`, `host-worker-1`, `host-worker-2`, ...) kèm sao lưu SQLite WAL tự động.<br>2. Chuyển đổi từng dự án còn lại (`proj-beta`, ...) theo cơ chế ngắt trước khi cấp.<br>3. Bật `crossHostReadOffload: true` cho từng dự án dùng Dedicated WIP Mirror + luật đa dạng sàn để mở khóa `Team of Reviewers` xuyên host, xuyên harness.<br>4. Nâng cấp giao diện `<org-portal>` lên `ViewDoc v1` + Config API nguyên bản; gỡ bỏ compatibility shim, bridge cũ và các luồng chuyển tải thủ công. | **Cổng Vận hành Ổn định Production:**<br>- Cụm đa dự án duy trì tải đồng thời dưới các giới hạn cứng về cư trú, compute và sức khỏe.<br>- Reviewer xuyên host fetch các WIP ref bất biến với 0 thực thi hook, 0 credential push canonical trên worker và 0 snapshot rò rỉ.<br>- `100%` bộ điều phối cũ được khai tử hoàn toàn. |
