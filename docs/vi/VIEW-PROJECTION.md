# Wolong — Đặc tả Versioned View Projection & Bề mặt Vận hành (`v1`)

> **Trạng thái:** Đặc tả thiết kế khởi tạo repo (`viewVersion: 1`)
> **Bản chuẩn tiếng Anh:** [`docs/VIEW-PROJECTION.md`](../VIEW-PROJECTION.md)
> **Tài liệu liên quan:** [`CONCEPT.md`](CONCEPT.md) · [`PRD.md`](PRD.md) · [`CONNECTOR-CONTRACT.md`](CONNECTOR-CONTRACT.md)

---

## 1. Mô hình Cốt lõi: Lõi Headless + Bản chiếu View cho UI Ngoài

Wolong kế thừa mẫu **Versioned View Projection** đã chứng minh hiệu quả ở broker cục bộ đơn người dùng (như `view.Doc` của Piggery), nâng cấp cho **môi trường vận hành nhóm đa principal, đa host**:

1. **Lõi Wolong không kèm Product Web UI.**
2. **Chính Core tính toán toàn bộ mô hình hiển thị** (`ViewDoc`) — bộ đếm tổng quan, cột trạng thái, tóm tắt task, hàng đợi Decision Inbox, quota host, sức khỏe connector và danh sách `allowedActions` trên từng dòng — rồi xuất qua HTTP/JSON Operator API có xác thực cùng luồng thông báo đổi trạng thái gọn nhẹ.
3. **Bất kỳ portal ngoài nào** (portal nội bộ tổ chức, dashboard team, plugin IDE) chỉ việc **vẽ lại đúng `ViewDoc`** và gửi lệnh/cấu hình trực tiếp về Operator API của Core. Portal không bao giờ tự tính lại state machine, luật topology hay quyền bấm nút.
4. **Break-Glass CLI/TUI (`wolong top`, `ps`, `tail`, `why`, `doctor`, `decide`, `stop`, `drain`)** dùng **chính xác cùng contract `ViewDoc` và `TailView`** với định danh độc lập hoàn toàn với portal ngoài.

---

## 2. Quy tắc Đánh Phiên bản & Tương thích

- Mọi bản chiếu mang trường số nguyên `version` (`const ViewVersion = 1`).
- **Thay đổi phá vỡ tương thích** (xóa trường hoặc đổi nghĩa trường) **BẮT BUỘC** tăng `version`. Client phải từ chối `version` lạ kèm thông báo nâng cấp thay vì hiển thị sai trạng thái.
- **Thay đổi bổ sung** (thêm trường tùy chọn) giữ nguyên `version`.
- Mọi `ViewDoc` đều mang `generatedAt` (Unix ms) và `snapshotEtag` để client làm mới gọn nhẹ khi có thông báo thay đổi mà không phải dựng giao thức vá delta phức tạp ở v1.

---

## 3. Bất biến `Row.Actions` Đa Principal & `principalKind`

Trong công cụ cục bộ 1 người dùng, `Row.Actions` chỉ phụ thuộc trạng thái dòng. Trong Wolong (đa người dùng, đa project):

1. Mọi lời gọi đã xác thực đều mang `principalKind: "human" | "service"` tường minh.
2. Core tính `allowedActions` trên từng dòng **theo đúng `principalId` và `principalKind` đang gọi API**.
3. **`allowedActions` tuyệt đối chỉ là gợi ý để vẽ nút tại thời điểm `generatedAt`, không phải giấy phép thực thi.**
4. Khi người dùng bấm nút trên portal hoặc gõ lệnh CLI, Core **kiểm tra lại danh tính principal, `principalKind`, trạng thái sổ hiện tại và revision của thực thể** trước khi ghi bất kỳ thay đổi nào. Thao tác cũ hoặc thiếu quyền sẽ fail-closed kèm lý do xung đột có cấu trúc.

---

## 4. Schema `ViewDoc` (`version: 1`)

```json
{
  "version": 1,
  "generatedAt": 1795434482000,
  "snapshotEtag": "etag_48291_usr_alice",
  "principal": {
    "principalId": "usr_alice",
    "principalKind": "human",
    "roles": ["operator", "decision_owner"],
    "projectScopes": ["proj_core_app", "proj_billing"]
  },
  "summary": {
    "tasksActive": 3,
    "tasksParked": 4,
    "tasksArchivedRecent": 12,
    "openDecisions": 2,
    "openBlockers": 1,
    "deliveryUncertainCount": 1,
    "hostsOnline": 2,
    "hostsDegraded": 0,
    "slotsUsed": 3,
    "slotsCapacity": 6
  },
  "tabs": [
    { "id": "all", "label": "All Active", "count": 7 },
    { "id": "proj_core_app", "label": "core-app", "count": 5 },
    { "id": "proj_billing", "label": "billing", "count": 2 },
    { "id": "archived", "label": "Archived", "count": 12 }
  ],
  "board": {
    "columns": [
      { "status": "active", "label": "Active" },
      { "status": "parked_needs_decision", "label": "Needs Decision" },
      { "status": "parked_blocked", "label": "Blocked" },
      { "status": "parked_waiting", "label": "Waiting (CI / Quota)" },
      { "status": "frozen_partition", "label": "Partition Frozen" },
      { "status": "done", "label": "Done" }
    ],
    "rows": [
      {
        "taskId": "task_CORE-184",
        "projectId": "proj_core_app",
        "externalRef": { "kind": "issue", "id": "CORE-184", "url": "https://..." },
        "title": "Migrate webhook payload to v2",
        "status": "parked_needs_decision",
        "lifecycleTier": "PARKED",
        "topologyShape": "builder_verifier",
        "evidenceFloor": "team_of_reviewers",
        "evidenceFloorStatus": "pending_before_acceptance",
        "homeHostId": "host_mac_mini_01",
        "leaseEpoch": 2,
        "stopState": null,
        "waitingReason": "Chờ dec_01J9X (tương thích ngược v1)",
        "waitDeadlineAt": 1795520882000,
        "updatedAt": 1795434100000,
        "allowedActions": ["inspect_tail", "decide", "pause", "stop"]
      }
    ]
  },
  "decisionInbox": [
    {
      "decisionId": "dec_01J9X",
      "decisionRevision": 1,
      "taskId": "task_CORE-184",
      "projectId": "proj_core_app",
      "escalationKind": "needs_decision",
      "authorityTier": "routine",
      "status": "open",
      "primaryChannel": "conn_slack_eng",
      "deliveryStatus": "delivered",
      "summary": "Có giữ tương thích payload webhook v1 cũ không?",
      "evidence": [
        "tests/webhook.spec.ts:84 đang kiểm tra các trường v1 cũ"
      ],
      "choices": [
        { "choiceId": "opt_keep_compat", "label": "1. Giữ tương thích v1 (khuyến nghị)" },
        { "choiceId": "opt_drop_v1", "label": "2. Bỏ v1, cập nhật lại test lỗi" }
      ],
      "defaultChoiceId": "opt_keep_compat",
      "costOfWaiting": "Chặn merge PR; phần dọn độc lập vẫn chạy tiếp.",
      "pendingAmendments": [],
      "createdAt": 1795434000000,
      "expiresAt": 1795520400000,
      "allowedActions": ["resolve_decision", "comment_amendment", "escalate_fallback"]
    }
  ],
  "hosts": [
    {
      "hostId": "host_mac_mini_01",
      "label": "mac-mini-01",
      "status": "online",
      "lastHeartbeatAt": 1795434478000,
      "harnesses": ["claude-code", "codex"],
      "quotaUsed": 2,
      "quotaLimit": 4,
      "openTasksCount": 4,
      "openTasksLimit": 8,
      "allowedActions": ["drain_host", "update_quota"]
    }
  ],
  "connections": [
    {
      "connectionId": "conn_slack_eng",
      "connectorType": "slack",
      "projectId": "proj_core_app",
      "status": "degraded",
      "queueDepth": 3,
      "circuitState": "half_open",
      "deliveryUncertainCount": 1,
      "lastError": "HTTP 504 timeout on delivery del_01J...",
      "allowedActions": ["inspect_failures", "pause_connection", "reconcile_uncertain"]
    }
  ],
  "alerts": [
    {
      "alertId": "alrt_01J...",
      "severity": "warn",
      "kind": "delivery_uncertain",
      "subjectId": "del_01J...",
      "message": "Bình luận outbound lên CORE-184 bị timeout; đang chờ đối chiếu.",
      "createdAt": 1795434300000
    }
  ],
  "details": {
    "task_CORE-184": {
      "mandateRevision": 1,
      "activeSeats": [],
      "recordedAssumptions": [
        { "id": "asm_1", "text": "Dùng snake_case cho DTO nội bộ", "status": "open" }
      ],
      "recentEvents": [
        { "seq": 48289, "at": 1795434000000, "kind": "decision.opened", "summary": "Mở dec_01J9X" },
        { "seq": 48290, "at": 1795434005000, "kind": "lifecycle.parked", "summary": "Nhả slot trên host_mac_mini_01" }
      ]
    }
  }
}
```

### Các Phân biệt Trạng thái Sống còn trong `ViewDoc`
- **`stopState`**: Phân tách rạch ròi:
  - `null` — chưa có yêu cầu dừng.
  - `"stop_requested"` — Core đã phát lệnh dừng cho `leaseEpoch` hiện tại.
  - `"host_confirmed_stopped"` — chỉ chấp nhận từ **đúng host sở hữu khớp `leaseEpoch`** của lệnh dừng.
  - `"lease_revoked_unconfirmed"` — đặt khi operator `human` chạy `declare_dead` trên host mất liên lạc; thu hồi quyền ghi trong sổ nhưng **không giả nhận** process từ xa đã tắt.
  - UI và CLI tuyệt đối không hiển thị `"đã kill"` nếu chưa có `"host_confirmed_stopped"`.
- **`evidenceFloorStatus`**: `"satisfied" | "pending_before_acceptance"`. Một task đang chạy `builder_verifier` trong khi sàn là `team_of_reviewers` là hợp lệ giữa chừng, nhưng nghiệm thu bị chặn cơ học cho tới khi sàn được thỏa mãn.
- **`deliveryStatus`** trên Decision Inbox: `"pending" | "delivered" | "delivery_uncertain" | "failed_fallback_active"`. Giúp con người nhìn thấy ngay tình trạng giao nhận bất định trước khi quyết định quá hạn.
- **`deliveryStatus: "failed_fallback_active"`**: một lượt giao có thể thao tác với `deliveryRole: "fallback"` đang có hiệu lực trên kênh phụ cho cùng `decisionRevision` cùng với `primary`; các lượt giao `mirror` vẫn chỉ đọc tuyệt đối.
- **`connections[].circuitState`**: `"closed" | "open" | "half_open"`.

---

## 5. `TailView` (`version: 1`) — Hoạt động Seat Rút gọn

Core **không** sao chép toàn bộ transcript LLM thô vào DB chính; sự thật bền nằm trong sổ, còn log thô ở lại host/harness. `TailView` lấy **bản tóm tắt chỉ đọc, giới hạn theo project** khi cần (giống `tail --view` của Piggery):

```json
{
  "version": 1,
  "taskId": "task_CORE-184",
  "seatId": "seat_lead_01",
  "hostId": "host_mac_mini_01",
  "lifecycleTier": "PARKED",
  "availability": "available",
  "lines": [
    { "at": 1795433950000, "kind": "fact", "text": "Scout đã kiểm tra tests/webhook.spec.ts:84" },
    { "at": 1795433995000, "kind": "decision_opened", "text": "Mở dec_01J9X (tương thích v1)" },
    { "at": 1795434005000, "kind": "lifecycle", "text": "Seat chuyển PARKED; đã nhả quota" }
  ]
}
```

- `availability`: `"available" | "host_offline" | "archived_summary_only" | "purged"`.
- `lines[].kind` là một chuỗi mở; các giá trị đã triển khai là `"fact" | "decision_opened" | "lifecycle" | "output"`. `"output"` là một dòng rút gọn, có giới hạn, đã che credential, về những gì seat in ra khi đang chạy (không bao giờ là transcript thô). Consumer phải hiển thị kind lạ thay vì bỏ dòng đó.

---

## 6. Write-Through HTTP Operator & Config API (Không Polling)

**Bất biến Xác thực Người dùng cuối:** Portal ngoài BẮT BUỘC chuyển tiếp credential đã xác thực của người dùng cuối tới Core. Service account của chính portal (`principalKind: "service"`) **không bao giờ** được coi là `human` principal cho quyết định thẩm quyền cao, nới policy hay `declare_dead`.

1. **Đọc & Thông báo Làm mới (Tối giản v1):**

   | Method và route | Mục đích |
   |---|---|
   | `GET /v1/view` | Snapshot `ViewDoc` đầy đủ theo principal (hỗ trợ `If-None-Match: <snapshotEtag>`) |
   | `GET /v1/view/events` (SSE) | Tín hiệu `view_changed` gọn nhẹ giới hạn theo project của người gọi; client làm mới qua `GET /v1/view` (không cần giao thức vá delta xuyên project ở v1) |
   | `GET /v1/tasks/{taskId}/tail` | `TailView` |
   | `GET /v1/seats` | Operator Seat Roster có giới hạn trang và phân trang keyset (contract đã triển khai ở §11) |
   | `GET /v1/config/{routing\|policy\|connections\|identity-bindings}` | Trả về `configRev` hiện tại, cấu hình đang có hiệu lực và mọi thay đổi đang chờ ranh giới kế tiếp |

2. **Ghi xuyên (Kiểm tra đồng bộ + Khóa đồng thời lạc quan + Audit):**
   - `POST /v1/decisions/{decisionId}/resolve` — gửi lựa chọn có cấu trúc (`expectedDecisionRevision`, `choiceId`). Đóng nguyên tử nếu quyết định đang `open` ở đúng revision đó.
   - `POST /v1/decisions/{decisionId}/amend` — mở quyết định sửa đổi thay thế cho một quyết định đã đóng (chỉ principal có thẩm quyền).
   - `POST /v1/tasks/{taskId}/commands` — `pause`, `resume`, `stop`, `archive`, `unarchive`, `reopen`.
   - `POST /v1/hosts/{hostId}/commands` — `drain`, `undrain`, `declare_dead` (chỉ operator `human`, bắt buộc lý do xác nhận).
   - `PUT /v1/config/{routing|policy|connections/{id}|identity-bindings}` — bắt buộc `expectedConfigRev` (từ chối ghi đè đồng thời với `409 Conflict`), kiểm tra schema và hướng thẩm quyền (`tighten` / `lateral` / `loosen`), lưu phiên bản mới tại Core và trả trạng thái áp dụng tường minh:
     - `"effective"` (có hiệu lực ngay — thao tác `tighten`)
     - `"accepted_next_boundary"` (đã lưu & hợp lệ, áp dụng từ task/bước/session kế tiếp — thao tác `lateral` và `loosen`).
     - Portal chỉ hiển thị *"Đang có hiệu lực (rev N)"* hoặc *"Đã xếp lịch cho ranh giới kế tiếp (rev N)"* khớp chính xác phản hồi của Core.

---

## 7. Tương đương Break-Glass CLI / TUI (`wolong`)

CLI `wolong` dựng sẵn nói chuyện trực tiếp với HTTP Operator API của Core bằng định danh operator `human` độc lập (không lệ thuộc portal ngoài):

| Lệnh | Mục đích | Mức quyền |
|---|---|---|
| `wolong top` | TUI trực tiếp vẽ từ `ViewDoc` + SSE `view_changed` | Đọc (theo phạm vi project) |
| `wolong ps [--json\|--view]` | Chụp trạng thái một lần (`--view` in raw `ViewDoc` JSON) | Đọc |
| `wolong seats [--project ID] [--host ID] [--task ID] [--state active\|released\|all] [--since UNIX_MS] [--limit N] [--cursor C] [--json]` | Danh sách seat, mới nhất trước, kèm usage từng seat và năng lực từng host | Đọc (theo phạm vi project) |
| `wolong tail <task\|seat> [-f]` | Xem dòng hoạt động `TailView` rút gọn | Đọc (theo phạm vi project) |
| `wolong why <task\|decision>` | Giải thích chính xác cổng/sàn/quota/quyền nào đang chặn | Đọc |
| `wolong doctor` | Chỉ ra task kẹt, partition đóng băng, `delivery_uncertain`, process/worktree mồ côi | Đọc |
| `wolong decide <decisionId> --choice <id>` | Chốt quyết định đang mở từ terminal (thường hoặc thẩm quyền cao break-glass) | `human` Principal AuthZ |
| `wolong stop <task>` / `wolong drain <host>` | Yêu cầu dừng / rút tải host (hiển thị `stop_requested` tới khi host xác nhận) | `human` Operator |
| `wolong host declare-dead <host> --reason "..."` | Thu hồi lease break-glass trên host mất liên lạc (`lease_revoked_unconfirmed`) | `human` Operator (ghi audit) |

---

## 8. Telemetry Vận hành Đã triển khai: `GET /v1/stats` và `wolong stats` (M9)

> **Ghi chú triển khai (M7–M12):** Các mục 8–11 mô tả contract đang được control plane Go hiện thực. Chúng chỉ bổ sung cho các quy tắc ViewDoc chuẩn mực phía trên, không nới bất kỳ bất biến nào về thẩm quyền, bằng chứng hay trạng thái dừng.

### 8.1 Contract Truy vấn HTTP

`GET /v1/stats` là route **chỉ dành cho Operator** (credential connector hoặc host nhận `403 wrong_credential_type`). Route nhận các query parameter tùy chọn:

| Query parameter | Kiểu trên wire | Ý nghĩa |
|---|---|---|
| `project` | chuỗi project id | Giới hạn mọi bộ đếm trong một project; bỏ trống nghĩa là mọi project |
| `since` | số nguyên không âm, Unix milliseconds | Mốc bắt đầu cửa sổ, tính cả biên; `0` hoặc bỏ trống nghĩa là từ đầu |
| `until` | số nguyên không âm, Unix milliseconds | Mốc kết thúc cửa sổ, không tính biên; `0` hoặc bỏ trống nghĩa là đến hiện tại |

Khi cả hai khác không, `until` phải lớn hơn `since`; giá trị sai nhận `400 bad_stats_query`. Usage được lọc theo thời điểm ghi nhận, task theo thời điểm tạo, decision theo thời điểm mở, verdict review theo thời điểm ghi nhận và sự kiện ledger theo thời điểm xảy ra.

Response là hình dạng `StatsResponse` đã triển khai:

```json
{
  "generatedAt": 1795434482000,
  "query": { "projectId": "proj_core_app", "since": 1795430000000, "until": 1795434482000 },
  "usage": {
    "records": 5,
    "unavailableRecords": 1,
    "inputTokens": 3400,
    "outputTokens": 1450,
    "cacheReadTokens": 200,
    "cacheWriteTokens": 100,
    "costRecords": 3,
    "costUsd": 0.65,
    "durationMs": 7500
  },
  "byProject": [],
  "byHost": [],
  "byDriverModel": [],
  "decisions": {
    "opened": 2,
    "closed": 1,
    "open": 1,
    "turnaround": { "count": 1, "meanMs": 60000, "p50Ms": 60000, "maxMs": 60000 }
  },
  "reviews": { "reviewedTasks": 2, "firstPassTasks": 1, "remediatedTasks": 1, "firstPassRate": 0.5 },
  "stuckLoops": 0,
  "blocked": 1,
  "tasks": {
    "total": 3,
    "byStatus": { "done": 1, "parked_blocked": 1, "active": 1 },
    "completed": 1,
    "completionTime": { "count": 1, "meanMs": 300000, "p50Ms": 300000, "maxMs": 300000 }
  }
}
```

Ngữ nghĩa usage cố ý conservative: một lượt chạy mà harness không báo usage sẽ tăng `unavailableRecords` và không cộng vào bất kỳ tổng số nào; một lượt có báo usage nhưng không biết chi phí sẽ không nằm trong `costRecords` hay `costUsd`. Chi phí chưa biết tuyệt đối không được hiển thị như miễn phí. `byProject`, `byHost` và `byDriverModel` nhúng cùng các tổng usage đó dưới khóa nhóm tương ứng. Turnaround của decision chỉ tính các decision do con người đóng. Thống kê review chỉ coi một task là first-pass khi chưa từng có verdict `defects_found` nào cho task đó.

### 8.2 Contract CLI

Lệnh đã triển khai là:

```text
wolong stats [--project ID] [--since UNIX_MS] [--until UNIX_MS] [--json]
```

CLI áp cùng kiểm tra timestamp không âm và `until > since` trước khi gọi `GET /v1/stats`. Không có `--json`, nó vẽ các nhóm usage, decision, review và sức khỏe vận hành. Có `--json`, nó in nguyên văn JSON `StatsResponse` nhận được. Lệnh không nhận positional argument và dùng token Operator API.

---

## 9. Contract Start-Gate qua Config API Đã triển khai (M9)

### 9.1 Schema `policy.startPolicies`

Payload của resource `policy` là hình dạng `PolicyConfig` đã triển khai. Mảng tùy chọn `startPolicies` cho biết loại signal nào được tự khởi động công việc trong một project, có thể thu hẹp còn một connection:

```json
{
  "hostQuotas": [],
  "blastRadiusRules": [],
  "startPolicies": [
    {
      "projectId": "proj_core_app",
      "connectionId": "conn_github_core_app",
      "autostartKinds": ["work_requested", "work_updated"],
      "requireVerified": true
    }
  ]
}
```

Các quy tắc trường do implementation cưỡng chế:

- `projectId` là bắt buộc.
- `connectionId` là tùy chọn; rỗng nghĩa là rule toàn project. Khi có, connection phải đã được bind và phải thuộc `projectId`.
- `autostartKinds` là bắt buộc và không rỗng. Mỗi phần tử thuộc tập signal kind đóng: `work_requested`, `work_updated`, `check_failed`, `check_passed`, `work_closed`. Trùng phần tử bị từ chối.
- `requireVerified` là tùy chọn và fail-closed: khi bỏ trống nó mặc định `true`. Chỉ giá trị `false` tường minh mới cho actor chưa xác minh tự khởi động.
- Mỗi scope `(projectId, connectionId)` chỉ có tối đa một rule. Rule theo connection cụ thể ghi đè rule toàn project cho connection đó, kể cả khi nó chặt hơn.

### 9.2 Thẩm quyền theo Hướng và Promotion ở Ranh giới Kế tiếp

Ghi policy dùng Config API có phiên bản sẵn:

```http
PUT /v1/config/policy
```

```json
{
  "expectedConfigRev": 0,
  "config": {
    "hostQuotas": [],
    "blastRadiusRules": [],
    "startPolicies": []
  },
  "reason": "document the initial start policy"
}
```

Chính Core, không phải caller, phân loại diff thành `tighten`, `lateral` hoặc `loosen`. Với mọi project có start policy bị chạm tới:

- một thay đổi thuần siết chặt chỉ cần có authority trong project đó và service principal cũng có thể thực hiện;
- một thay đổi lateral hoặc loosen đòi hỏi principal `human` có `policy_loosen` trong chính project đó; authority ở một project không bao giờ bao trùm project khác;
- hành vi hỗn hợp hoặc không xếp hạng được sẽ được phân loại `loosen` khi nó có thể làm rộng điều được autostart.

Response nêu `configRev`, `direction` và `status`. Một `tighten` có hiệu lực ngay với `"effective"`. Một `lateral` hoặc `loosen` là `"accepted_next_boundary"`: đã được kiểm tra và lưu, nhưng chưa có hiệu lực tới ranh giới tự nhiên kế tiếp — mở một task, nhận một seat, hoặc xếp một task. Khi promotion, Core kiểm tra lại tài liệu với trạng thái sống và kiểm tra lại authority hiện tại của người đề xuất; thay đổi xếp hàng không còn hợp lệ hoặc không còn quyền bị hủy kèm denial đã ghi sổ. Promotion không hồi tố: một task đã mở giữ nguyên authority và trạng thái lease lúc nó mở.

Dạng CLI là:

```text
wolong config get policy
wolong config put policy --expected-rev N (--file PATH | --json JSON) [--reason TEXT]
```

`config get` in `configRev`, `effectiveRev`, payload đang có hiệu lực và mọi thay đổi đang chờ. `config put` bắt buộc revision mới nhất đã chấp nhận qua `--expected-rev` (`0` khi tạo lần đầu); giá trị cũ bị từ chối bằng `409 Conflict`.

### 9.3 Đánh giá Start-Gate khi Chạy

Với một task hoàn toàn mới, start gate xác định chỉ đọc project của connection đã bind, `signalKind` của signal và `actor.verifiedByPlatform`. Nó không bao giờ đọc `untrustedPayload`, nên text hay metadata trong signal không thể cấp authority.

Khi tài liệu policy hiệu lực quản trị project đó (ít nhất một entry `startPolicies` nhắc tới project), chỉ tài liệu đó quyết định: rule theo connection thắng, nếu không có thì dùng rule toàn project, nếu cả hai đều không có thì không autostart. Chỉ project không có rule nào trong tài liệu mới rơi về hàng legacy theo project; khi cả hai đều vắng mặt, kết quả là `no_start_policy`. Các lý do từ chối khác là `signal_kind_not_autostart` và `actor_not_verified`; thành công là `policy_allows_autostart`.

Signal được cấp quyền tạo task có write authority ở lease epoch `1` và xếp task vào hàng chờ placement. Signal bị từ chối tạo task chỉ đọc ở lease epoch `0`, parked dạng `parked_needs_decision`, và mở decision start-gate tầng `policy_loosen` với các lựa chọn `grant_write` và `keep_read_only`. Decision start-gate này khác với escalation blocked của M9 mô tả bên dưới.

---

## 10. Bề mặt Host Runner và Vòng Thực thi Đã triển khai (M7–M9)

### 10.1 `wolong host-runner` và `--projects-file`

`wolong host-runner` (alias `wolong runner`) chạy đúng một host trong một process riêng, có thể trên một máy khác:

```text
wolong host-runner [--api URL] --host-id ID [--host-token TOKEN] --workspace-root DIR
    [--repo DIR --verify-cmd CMD [--base-branch REF]] [--projects-file PATH]
    [--runner-interval D] [--heartbeat-interval D] [--full-access-builders]
    [--claude-bin PATH] [--codex-bin PATH] [--devin-bin PATH] [--harness-timeout D] ...
```

Nó chỉ xác thực bằng host credential (`--host-token` hoặc `WOLONG_HOST_TOKEN`, không bao giờ `WOLONG_TOKEN`) gắn với `--host-id`, yêu cầu ít nhất một live harness driver (`--claude-bin`, `--codex-bin` hoặc `--devin-bin`), và yêu cầu cấu hình công việc qua `--repo` hoặc `--projects-file`. Có thể dùng đồng thời `--repo` và `--projects-file`: các entry trong file mô tả project riêng của chúng, `--repo` là repository fallback cho project không được liệt kê, còn `--verify-cmd` là lệnh verification mặc định cho entry bỏ trống `verifyCmd`. Operator đăng ký host từ xa trước bằng `wolong host register`; heartbeat đầu tiên có xác thực sẽ quảng bá capability harness thật của runner và làm host có thể nhận việc.

`--projects-file` là đúng một object JSON chặt, ánh xạ project id tới entry có dạng:

```json
{
  "proj_core_app": {
    "repoPath": "/srv/repos/core-app",
    "baseBranch": "main",
    "verifyCmd": "go test ./...",
    "deliveryMode": "rebase-merge",
    "artifactExcludes": ["__pycache__", "*.pyc"]
  },
  "proj_hooked_app": {
    "repoPath": "/srv/repos/hooked-app",
    "verifyCmd": "make verify",
    "deliveryMode": "hook",
    "deliveryHook": "./scripts/publish.sh"
  }
}
```

File từ chối key lạ, project id trùng, document thừa phía sau, project id rỗng và `repoPath` rỗng. `baseBranch` và `verifyCmd` là tùy chọn trong từng entry, nhưng entry không có `verifyCmd` cần mặc định `--verify-cmd`. `deliveryMode` là opt-in và không bao giờ được kế thừa bởi các project entry:

| `deliveryMode` | Hành vi đã triển khai |
|---|---|
| bỏ trống hoặc `""` | Không giao gì; completion được ghi đúng như trước |
| `"rebase-merge"` | Rebase commit đã nghiệm thu lên tip base hiện tại, verify lại commit sau rebase, rồi fast-forward `baseBranch` dưới delivery lock của repository; yêu cầu base branch |
| `"hook"` | Rebase lên tip base đã cấu hình (hoặc HEAD hiện tại của repository nguồn nếu không có base branch), verify, rồi chạy `deliveryHook` bằng `sh -c` trong worktree của task |

`deliveryHook` chỉ hợp lệ với `"hook"` và nhận `WOLONG_TASK_ID`, `WOLONG_PROJECT_ID`, `WOLONG_BRANCH`, `WOLONG_BASE_BRANCH`, `WOLONG_COMMIT`, `WOLONG_LEASE_EPOCH`. Xung đột rebase, verification sau rebase thất bại, mất worktree, worktree bẩn hoặc hook lỗi đều trở thành blocked escalation chứ không phải completion âm thầm.

`artifactExcludes` (tùy chọn, theo từng entry) liệt kê các pattern đường dẫn của artifact build hoặc tool của project (cú pháp `path.Match`, so khớp với toàn bộ đường dẫn tương đối hoặc với một thành phần bất kỳ của đường dẫn; pattern tuyệt đối và `..` bị từ chối). Runner không bao giờ commit thay builder một đường dẫn khớp pattern và không bao giờ coi nó là công việc chưa commit.

`--harness-timeout D` (trên `wolong serve` và `wolong host-runner`) giới hạn mọi phiên seat mà runner chạy: một seat vẫn còn chạy sau `D` bị kill cùng toàn bộ cây process và thất bại dưới dạng `seat_timeout`. Nó cũng là timeout phiên mặc định của mọi live harness driver. Bỏ trống (hoặc `0`) giữ mặc định `30m` của runner; giá trị âm bị từ chối khi khởi động.

### 10.2 Xác thực Host API và Các Route

Mọi route runner `/v1/hosts/{hostId}/...` yêu cầu host credential gắn đúng với `hostId` trong path. Credential Operator và connector nhận `403 wrong_credential_type`; host credential gắn với host khác nhận `403 host_not_bound`. Sau đó Core fence các ghi của lease-holder theo home host và đúng lease epoch, và các ghi của read-only seat theo host đang giữ seat hoạt động. Lỗi dùng envelope chung:

```json
{
  "error": { "kind": "conflict", "code": "fence_stale_epoch", "message": "..." }
}
```

Bề mặt host-runner đã triển khai gồm:

| Method và route | Contract request / response |
|---|---|
| `POST /v1/hosts/{hostId}/heartbeat` | `HostHeartbeat` (`harnesses`, `capabilities`, `heldLeases`) → `HostHeartbeatAck` (`accepted`, `serverTime`, `resumed`, `fenced`, `stopRequested`) |
| `POST /v1/hosts/{hostId}/stop-confirmations` | `StopConfirmation` (`taskId`, `leaseEpoch`) → `recorded`, `taskId`, và `stopState` `host_confirmed_stopped` |
| `POST /v1/hosts/{hostId}/checkpoints` | `CheckpointReport` (`taskId`, `leaseEpoch`, `wipBranch`, `nativeSessionId`, `workspacePath`, `detail` tùy chọn) → `checkpointId` |
| `GET /v1/hosts/{hostId}/runnable` | → `tasks`: các write task runnable và scout chỉ đọc của host này |
| `GET /v1/hosts/{hostId}/seats` | → `seats`: các seat chỉ đọc mà Core đặt lên host này |
| `POST /v1/hosts/{hostId}/seats/dispatch` | `SeatDispatchRequest` (`taskId`, `seatId`, `driverId`, `snapshotRef`, metadata routing/review/fencing tùy chọn) → `SeatSlot` |
| `POST /v1/hosts/{hostId}/seats/release-read-only` | → số slot chỉ đọc đã nhả |
| `POST /v1/hosts/{hostId}/seats/{slotId}/release` | → nhả một slot theo id |
| `POST /v1/hosts/{hostId}/tasks/{taskId}/seats/{seatId}/release` | → nhả một seat của task theo seat id |
| `POST /v1/hosts/{hostId}/seats/admit` | `SeatAdmitRequest` (`taskId`, `driverId`, `authority`) → `admitted` |
| `POST /v1/hosts/{hostId}/lead/acquire` | `LeadAcquireRequest` (`taskId`, `leaseEpoch`) → acknowledgement |
| `POST /v1/hosts/{hostId}/activity` | `SeatActivityRequest` (`taskId`, `seatId`, `kind`, `summary`) → acknowledgement |
| `POST /v1/hosts/{hostId}/facts` | `CompletionFactsRequest` (`taskId`, `leaseEpoch`, `facts`) → `BlastRadiusEvaluation` |
| `POST /v1/hosts/{hostId}/failures` | `CycleFailureRequest` (`taskId`, `leaseEpoch`, `phase`, `familyKey`, `summary`) → `escalated`, `decisionId` tùy chọn |
| `POST /v1/hosts/{hostId}/escalations` | `EscalationRequest` (`taskId`, `leaseEpoch`, `attempts`, `summary`) → `decisionId` |
| `POST /v1/hosts/{hostId}/complete` | `CompleteTaskRequest` (`taskId`, `leaseEpoch`, `delivery` tùy chọn) → acknowledgement |
| `POST /v1/hosts/{hostId}/blocked` | `EscalateBlockedRequest` (`taskId`, `leaseEpoch`, `summary`, `errorExcerpt`) → `decisionId` |
| `POST /v1/hosts/{hostId}/usage` | `RecordSeatUsageRequest` (`taskId`, `leaseEpoch`, `seatId`, `dedupKey`, các trường token/cost/duration, `usageSource`) → `recorded`, `duplicate` tùy chọn |
| `POST /v1/hosts/{hostId}/reviews` | `ReviewVerdictRequest` (`taskId`, `leaseEpoch`, `commitSha`, `seatId`, `driverId`, `model`, `verdict`, `summary`) → acknowledgement |
| `GET /v1/hosts/{hostId}/tasks/{taskId}/reviews?epoch=N&commit=SHA` | → các verdict review đã ghi, chỉ home host của task đọc được; `epoch` phải là lease epoch nguyên dương và `commit` không được rỗng |
| `POST /v1/hosts/{hostId}/assumptions` | `AssumptionInput` (`taskId`, `leaseEpoch`, `dedupKey`, `text`) → `Assumption` |
| `POST /v1/hosts/{hostId}/decisions` | `HostDecisionInput` (`taskId`, `leaseEpoch`, `dedupKey`, `summary`, `evidence`, `choices`, `defaultChoiceId`, `costOfWaiting`) → `decisionId`, `revision`, `status` |
| `POST /v1/hosts/{hostId}/decisions/batch` | `HostDecisionBatch` (`taskId`, `leaseEpoch`, `decisions`, `dropped` tùy chọn) → `decisions` (kèm `dedupKey`), `overflow`, `cap`; mở nguyên tử mọi câu hỏi độc lập tới trần decision mở trong một đợt park |
| `GET /v1/hosts/{hostId}/routing` | → `RoutingConfig` đang hiệu lực |
| `GET /v1/hosts/{hostId}/policy` | → `PolicyConfig` đang hiệu lực |

Usage report của seat là append-only và idempotent trên `dedupKey`: một lần lặp trả `recorded:false` với `duplicate:true` thay vì lỗi. `costUsd` nullable vì chi phí chưa biết không phải chi phí bằng không.

Đăng ký host là route riêng `POST /v1/hosts` chỉ cho human operator, với `hostId`, `label`, `quotaLimit` và `openTasksLimit`. Một remote host vừa đăng ký bắt đầu ở trạng thái partitioned và chưa thể nhận việc tới khi heartbeat đầu tiên của runner tới.

### 10.3 Điểm chính Funnel và Remote-Seat (M7–M8)

Scout Ambiguity Funnel tách assumption kỹ thuật nội bộ khỏi decision của con người:

- `POST /v1/hosts/{hostId}/assumptions` ghi một assumption untrusted có giới hạn. `leaseEpoch` là `0` cho scout chỉ đọc và là đúng write epoch cho builder; `dedupKey` làm retry idempotent theo `(task, leaseEpoch)`.
- `POST /v1/hosts/{hostId}/decisions` mở một `needs_decision` có cấu trúc và park task tới khi con người phán quyết. Core ép authority tier thành `routine` và purpose thành `generic`; output untrusted của seat không thể xin authority hay giả dạng decision start-gate/policy.
- Một `dedupKey` decision phát lại trả về decision gốc mà không thay đổi nó. Các ruling đã đóng (tập mới nhất có giới hạn, xếp cũ trước) và các assumption còn mở được mang trong `RunnableTask.rulings` và `RunnableTask.assumptions` khi builder chạy lại.
- Runnable work được phân loại tường minh: `kind: "scout"` là task chỉ đọc đang chờ phán quyết start-gate, còn `kind: "write"` là công việc ghi đang active ở một lease epoch.

Contract remote-seat giữ việc review độc lập có thể tái hiện và được fence:

- `SeatDispatchRequest.snapshotRef` ghim đúng commit/tree mà seat review; fencing `leaseEpoch` tùy chọn từ chối dispatch review cho một lease đã chuyển tiếp.
- `PlacedSeat` mang danh tính task, home host, seat id, driver/model/thinking, lease epoch, snapshot, branch, changed files và base commit mà runner nhận cần. Title và body vẫn là dữ liệu untrusted.
- `POST /reviews` chỉ được chấp nhận từ host đang giữ seat chỉ đọc active `(taskId, seatId)` ghim đúng `commitSha` và lease epoch đó. Seat crash không ghi verdict và vì vậy không bao giờ làm đạt evidence floor.
- Slot chỉ đọc được nhả tường minh, và review seat chạy trên checkout/snapshot tách rời thay vì worktree mutable của builder.

### 10.4 Lỗi Seat Tạm thời và Blocked Escalation (M9)

Một lỗi seat tạm thời — không launch được (`seat_launch`), harness crash/error (`seat_error`), timeout (`seat_timeout`), hoặc thiếu verdict từ xa — không phải bằng chứng về lỗi trong công việc. Nó không tính là execution cycle thất bại và không ghi verdict review.

Khi còn ngân sách retry, runner giữ task chờ theo backoff mũ: mặc định tối đa `3` lần retry, lần chờ đầu bằng hai lần poll interval của runner (poll interval mặc định là `2s`), thời gian chờ nhân đôi mỗi lần retry, và cap mặc định là `5m`. Một seat thành công sẽ xóa số lần retry của nó.

Khi ngân sách cạn, runner gọi `POST /v1/hosts/{hostId}/blocked` với `errorExcerpt` súc tích. Trước khi rời host, excerpt được loại escape terminal/ký tự điều khiển, các chuỗi có dạng credential bị che, newline được làm phẳng, và kết quả giới hạn `400` rune; nó gồm lỗi và tối đa ba dòng output không rỗng cuối cùng khi có.

Core yêu cầu `errorExcerpt` không rỗng, fence request theo home host và đúng lease epoch, nhả compute của task, mở escalation kind `blocked` (không bao giờ `needs_decision`) với các lựa chọn `retry_fresh` và `abort_task`, rồi park task ở `parked_blocked`. Phán quyết `retry_fresh` đưa task chạy lại; `abort_task` kết thúc nó qua đường abort task thông thường.

### 10.5 Gia cố Pilot-Drift (M10)

Các hành vi đã triển khai này là bổ sung và giữ nguyên mọi bất biến thẩm quyền, fencing và audit ở trên, đồng thời mở rộng funnel sang hỏi nhiều câu nguyên tử trong mỗi đợt park (`CONCEPT.md`, `PRD.md` FR-2.9).

- **Delivery gắn với commit đã được review.** Delivery `rebase-merge` và `hook` suy ra thứ được giao từ commit đã nghiệm thu (`RunnableTask.commitSha`, commit mà fact verification và mọi verdict mô tả), không bao giờ từ nơi task branch đang trỏ tới. Commit đã nghiệm thu được rebase lên tip base trong một scratch checkout detached, được verify tại đó, và chỉ sau đó task branch mới được chuyển tới kết quả và base được fast-forward (hoặc hook được chạy). Một task branch đã đi quá commit đã nghiệm thu tới một commit chưa ai review là một blocked escalation (`the task branch moved past the reviewed commit`): commit đó không bao giờ được giao và task không bao giờ được hoàn tất vì nó. Runner khởi động lại chỉ nhận ra một lần rebase hoặc delivery trước đó qua delivery record của chính nó (lease epoch, commit đã nghiệm thu, tip base, commit sau rebase, đã verify), lưu dưới workspace root, nằm ngoài write scope của mọi builder; với `rebase-merge`, commit đã nghiệm thu đã có sẵn trong base branch cũng được tính là đã giao.
- **Verification chứng minh đúng commit.** Runner chạy `verifyCmd` trong một checkout detached của commit ứng viên, không bao giờ trong worktree của task: những gì verification ghi ra (ví dụ `__pycache__/`) không bao giờ làm bẩn worktree, và file untracked trong worktree không bao giờ ảnh hưởng kết quả.
- **Một crash không bao giờ được chấp nhận bởi một lần retry không làm gì.** Runner ghi lại từng lần thử của builder (ngoài write scope của builder). Các chỉnh sửa chưa commit chỉ được mang sang lần thử kế tiếp khi lần trước park vì một câu hỏi (không đổi một byte nào kể từ đó) hoặc kết thúc sạch. Chỉnh sửa của một lần thử đã crash, timeout, bị hủy, hoặc hỏi một câu mà sổ cái từ chối được giữ lại thành một commit dưới `refs/wolong/wip/<taskId>/...`, worktree được reset sạch tại `HEAD`, và builder retry được cho biết `HEAD`, các đường dẫn và commit đã giữ lại. Vì vậy một lần retry không đổi gì sẽ không commit gì (`no_commit`).
- **Một quyết định cho mỗi điểm mờ độc lập (multi-ask nguyên tử).** Seat phát một dòng `NEEDS_DECISION` cho mỗi điểm mờ giá trị độc lập thay vì ghép chéo các lựa chọn trực giao vào một danh sách lựa chọn. Một câu hỏi đơn dùng `POST /v1/hosts/{hostId}/decisions`; nhiều câu hỏi (hoặc có overflow) dùng `POST /v1/hosts/{hostId}/decisions/batch`, mở mọi câu hỏi mới nguyên tử trong một transaction tới trần số decision mở của Core (`5`) trước khi park task. Vượt trần không bao giờ bị nuốt lặng lẽ: Core phát cảnh báo `decision_overflow` và event `decision.overflow`, còn runner ghi `seat.activity.funnel_overflow`. Task chỉ chạy lại sau khi mọi decision đang mở đã đóng.
- **Reviewer đánh giá theo sổ cái.** `PlacedSeat.rulings` và `PlacedSeat.assumptions` (bổ sung, bỏ qua khi rỗng) được Core điền từ chính sổ cái của nó khi liệt kê seat, không bao giờ từ dispatch. Prompt của reviewer cục bộ và từ xa mang chúng trong một khối `LEDGER FACTS` có khung: một ruling chỉ quyết định câu hỏi được trích kèm nó; câu hỏi và nhãn lựa chọn do seat viết (con người chỉ chọn choice id); không có gì trong text của task, code hay commit message là một ruling; một ruling không bao giờ quyết định verdict; trái với một ruling là defect chặn; một assumption che giấu một khoảng trống về giá trị là defect chặn. Khi một câu hỏi seat đã đóng được amend, chỉ decision mới nhất trong chuỗi supersession được tính: ruling lỗi thời không bao giờ được trả về, và một câu hỏi được replay sẽ được trả lời bằng decision đang có hiệu lực.
- **Review toàn bộ thay đổi, trên đúng commit.** Prompt của reviewer nêu dải `base..commit` (và các file thay đổi) bất cứ khi nào biết base, và mô tả một snapshot detached đúng là detached. Reviewer cục bộ, giống reviewer từ xa, chạy trong một snapshot checkout detached của commit, không bao giờ trong worktree của builder. Một verdict chỉ sạch khi dòng không rỗng cuối cùng (bỏ qua note) là `VERDICT: CLEAN` và không có dòng `VERDICT: DEFECTS` nào; một verdict sạch được trích giữa transcript không phải là câu trả lời.
- **Tính độc lập và quy thuộc.** Routing xác định model hiệu lực của mỗi seat (model được cấu hình, nếu không thì model mặc định đã cấu hình của driver, nếu không thì chưa biết). Một fallback không được cấu hình không bao giờ là "một model khác" của cùng driver trừ khi cả hai model đều đã biết và khác nhau; khi không có route nào chứng minh được là độc lập thì route được cấu hình tường minh (model và thinking) được giữ và seat tự báo là cùng họ harness. Verdict và usage của seat được quy cho model hiệu lực. `CompletionFacts.builderDriverId`, `builderModel` và `builderThinking` ghi route thực tế của builder cùng với fact của nó và được trả lại trên `RunnableTask` (cùng tên), nên một lần review sau khi khởi động lại vẫn độc lập với route đó.
- **Host không đồng nhất.** `RunnableTask.placeableDrivers` (task write; Core cũ bỏ qua) ánh xạ các driver mà các host online, không draining khác đã quảng bá tới capability của chúng, nên home host có thể route một seat chỉ đọc tới một harness mà chỉ host khác chạy; Core vẫn chọn host và kiểm tra lại ceiling của nó. `SeatDispatchRequest.declinedHostIds` (tối đa `16`) liệt kê các host đã trả seat lại mà không có verdict trong cycle hiện tại: chúng chỉ được thử sau mọi host đủ năng lực khác, kể cả host đang được tránh.
- **Ngân sách seat và watchdog chạy không giới hạn.** Cờ wall-clock `--harness-timeout` mặc định là `0` (không giới hạn để task nặng đang chạy tích cực không bao giờ bị cắt giữa chừng; giá trị dương đặt trần cứng tùy chọn). Hai lớp bảo vệ đi kèm: `--harness-idle-timeout` (mặc định `15m`, `0` để tắt) chỉ diệt cây tiến trình của seat thành `seat_timeout` khi seat im lặng không sinh bất kỳ output/hoạt động nào suốt khoảng đó; `--seat-warn-after` (mặc định `30m`, `0` để tắt) không bao giờ diệt seat, mà chỉ phát một dòng tail mềm `seat.activity.long_running` và một cảnh báo `seat_long_running` (đã khử trùng) trên `ViewDoc.alerts` / `wolong doctor`. `SeatDispatchRequest.seatTimeoutMs` (tối đa bảy ngày; `0` khi không giới hạn) mang ngân sách wall-clock tùy chọn và được trả lại qua `PlacedSeat.seatTimeoutMs`; khi có đặt, host chạy seat áp dụng mức nhỏ hơn giữa ngân sách đó và trần riêng của mình và host dispatch chờ đúng ngân sách đó cộng khoảng grace.
- **Che giấu thông tin nhạy cảm.** Mọi dòng hoạt động seat rút gọn được che các chuỗi có dạng credential bởi runner trước khi gửi và bởi Core trước khi ghi (và lần nữa khi dựng tail). Output của một phiên codex đang chạy chỉ là text đã rút gọn: không bao giờ là một JSONL event frame, dù đang chạy hay khi thoát mà không có message.
- **ViewDoc.** `details.<taskId>.activeSeats` liệt kê các seat đang giữ slot sống, đọc trong cùng snapshot. `details.<taskId>.recentEvents` loại các dòng `seat.activity.output` (chúng thuộc về tail), nhờ đó các event vòng đời và decision vẫn hiển thị. Một task chờ nhiều decision đang mở có `waitingReason` nêu tên chúng (ví dụ `Waiting on dec_a, dec_b (2 open decisions)`) và `waitDeadlineAt` sớm nhất; một task `frozen_partition` giữ `host_partitioned` và deadline partition của nó.
- **Telemetry.** Một entry `modelUsage` của Claude có `costBasis` là `"unknown"` giữ lại token và để lần chạy không có giá (`costUsd` null). Một con số token codex không hợp lệ làm báo cáo thành `unavailable` thay vì một giá trị `0` được báo cáo. `wolong stats` in `-`, không phải `0`, cho tổng token của một nhóm không có lần chạy nào được báo cáo.

---

## 11. Operator Seat Roster Đã triển khai: `GET /v1/seats` và `wolong seats` (M12)

### 11.1 Phạm vi, Xác thực và Ủy quyền

`GET /v1/seats` là Operator Seat Roster: một lần đọc chỉ đọc, có giới hạn trang, mới nhất trước từ sổ seat, trả lời seat nào đã chạy, ở đâu, trên host nào, trong bao lâu và đã tiêu thụ gì, kèm năng lực hiện tại của từng host. Nó đọc sổ hiện có và không ghi gì. Endpoint này cố ý tách khỏi `ViewDoc v1` để view giữ kích thước nhỏ và ETag ổn định.

`ViewDoc v1` không thay đổi và vẫn tương thích ngược. Cụ thể, `details.<taskId>.activeSeats[]` vẫn liệt kê các seat đang giữ slot sống trong cùng snapshot. Seat roster không thêm trường nào vào `ViewDoc`, và client v1 hiện có không cần di chuyển gì.

Route này **chỉ dành cho Operator** và dùng envelope lỗi chung. Token Operator API thuộc cả hai loại principal (`human` hoặc `service`) đều có thể dùng nó, tùy theo grant project của principal:

- bearer token thiếu hoặc sai dạng nhận `401` với kind `unauthenticated`, code `missing_token`; token không biết nhận `401` với kind `unauthenticated`, code `invalid_token`;
- credential connector hoặc host hợp lệ nhận `403` với kind `denied`, code `wrong_credential_type` — credential không bao giờ được âm thầm nâng sang bề mặt khác;
- principal đã xác thực nhưng sổ không biết nhận `403` với kind `denied`, code `unknown_principal`;
- hỏi một `project` mà principal không có grant nhận `403` với kind `denied`, code `no_authority`.

Khi không có `project`, roster chỉ chứa seat của các task thuộc project mà principal có grant. `project` thu hẹp tập đó còn một project được cấp quyền. `task` chỉ thu hẹp bên trong phạm vi project đã được ủy quyền và không bao giờ mở rộng nó: nêu một task ngoài các project caller nhìn thấy sẽ trả một danh sách seat rỗng, không rò rỉ và cũng không cấp quyền. Khi không có filter `project`, principal không có grant nào nhận `200` với `seats: []` và `hosts: []` (cả hai đều là array thật, không bao giờ `null`). Kiểm tra query diễn ra trước ủy quyền trong sổ, nên input sai dạng là `400` ngay cả khi principal vốn sẽ bị từ chối.

Host không thuộc sở hữu của project. Với caller có ít nhất một grant, `hosts[]` báo năng lực hiện tại của mọi host — chỉ bị thu hẹp bởi query parameter `host` — và `quotaUsed` đếm các slot active trên mọi project, kể cả project caller không nhìn thấy.

### 11.2 Query Parameter và Phân trang

Các query parameter tùy chọn đã triển khai là:

| Query parameter | Kiểu trên wire | Ý nghĩa |
|---|---|---|
| `project` | chuỗi project id | Giới hạn các dòng seat trong một project; caller phải có grant trong đó. Bỏ trống hoặc rỗng nghĩa là mọi project được cấp quyền |
| `host` | chuỗi host id | Giới hạn các dòng seat và `hosts[]` trong một host id. Bỏ trống hoặc rỗng nghĩa là không giới hạn host |
| `task` | chuỗi task id | Giới hạn các dòng seat trong một task bên trong phạm vi project đã ủy quyền; không bao giờ mở rộng phạm vi đó. Bỏ trống hoặc rỗng nghĩa là không giới hạn task |
| `state` | `active` \| `released` \| `all` | Giới hạn theo trạng thái slot. Bỏ trống hoặc `all` nghĩa là cả hai trạng thái; giá trị phân biệt hoa thường |
| `since` | số nguyên không âm, Unix milliseconds | Biên dưới tính cả biên trên `startedAt`; bỏ trống hoặc `0` nghĩa là không có biên dưới |
| `limit` | số nguyên `1..500` | Số seat mỗi trang. Bỏ trống nghĩa là mặc định server `100`; tối đa là `500` |
| `cursor` | chuỗi cursor mờ | Tiếp tục sau `nextCursor` của trang trước |

`host` và `task` là filter, không phải kiểm tra lookup hay ủy quyền: một id không biết trả về các dòng seat rỗng (và với `host`, `hosts[]` rỗng), không phải `404`. Chỉ `project` là ranh giới ủy quyền.

Mỗi query parameter chỉ được xuất hiện tối đa một lần; tham số trùng nhận `400` với kind `invalid`, code `bad_seats_query`. Khi có mặt, `state` và `cursor` không được rỗng. `since` phải parse được thành một giá trị Unix millisecond nguyên không âm. `limit` phải là số nguyên từ `1` tới `500`; khác với khi bỏ trống, `limit=0` tường minh là không hợp lệ. `state` lạ hoặc sai dạng, cursor sai dạng, hoặc bất kỳ vi phạm nào trên cũng nhận `400 invalid bad_seats_query`. Một tham số đơn lẻ ngoài bảng này hiện được implementation bỏ qua, nhưng client không được dựa vào sự khoan dung đó.

Các dòng seat được xếp theo `(startedAt DESC, slotId DESC)`. `nextCursor` chỉ có mặt khi còn một trang nữa. Nó là cursor keyset base64url mờ trên thứ tự đó: client phải coi nó là mờ, truyền lại nguyên văn qua `cursor`, và lặp lại cùng các filter với nó. Vì đây là vị trí keyset chứ không phải offset, một seat bắt đầu sau khi trang trước đã đọc không làm lệch trang kế tiếp.

### 11.3 Hình dạng Wire của Response và Ngữ nghĩa Trường

Response là hình dạng `SeatsResponse` đã triển khai:

```json
{
  "asOf": 1795434482000,
  "seats": [
    {
      "slotId": "sl_01J...",
      "taskId": "task_CORE-184",
      "projectId": "proj_core_app",
      "hostId": "host_mac_mini_01",
      "seatId": "lead",
      "role": "lead",
      "driverId": "claude-code",
      "model": "claude-sonnet-4-5",
      "readOnly": false,
      "state": "active",
      "startedAt": 1795434400000,
      "durationMs": 82000,
      "usage": {
        "source": "reported",
        "inputTokens": 100,
        "outputTokens": 50,
        "cacheReadTokens": 10,
        "cacheWriteTokens": 5,
        "totalTokens": 165,
        "costUsd": 0.25
      }
    }
  ],
  "hosts": [
    {
      "hostId": "host_mac_mini_01",
      "label": "mac-mini-01",
      "status": "online",
      "draining": false,
      "quotaUsed": 2,
      "quotaLimit": 4,
      "quotaIdle": 2
    }
  ],
  "nextCursor": "eyJ..."
}
```

Các trường mức cao nhất:

| Trường | Kiểu | Ý nghĩa |
|---|---|---|
| `asOf` | số nguyên Unix milliseconds | Thời điểm snapshot sổ của response; duration của seat active chạy tới thời điểm này |
| `seats` | array | Một trang các giá trị `SeatRecord`, mới nhất trước; luôn là array, kể cả khi rỗng |
| `hosts` | array | Các dòng năng lực `SeatHost` xếp theo `hostId`; luôn là array, kể cả khi rỗng |
| `nextCursor` | string | Cursor mờ của trang kế; chỉ có mặt khi còn một trang nữa |

Mỗi phần tử `seats[]` có các trường:

| Trường | Kiểu | Ý nghĩa |
|---|---|---|
| `slotId` | string | Id sổ của seat slot |
| `taskId` | string | Task mà seat phục vụ |
| `projectId` | string | Project sở hữu task |
| `hostId` | string | Host đang giữ slot |
| `seatId` | string | Định danh seat trong task |
| `role` | string | Role suy ra, hoặc chuỗi rỗng khi chưa biết; cách suy ra là chính xác và không bao giờ đoán |
| `driverId` | string | Driver ghi trên slot, hoặc driver không rỗng mới nhất được báo trong usage khi slot không có |
| `model` | string | Model của dispatch, hoặc model không rỗng mới nhất được báo trong usage khi dispatch không có; bỏ qua khi rỗng |
| `readOnly` | boolean | Slot có giữ một seat chỉ đọc hay không |
| `state` | string | `active` hoặc `released` |
| `startedAt` | số nguyên Unix milliseconds | Thời điểm slot bắt đầu |
| `releasedAt` | số nguyên Unix milliseconds | Thời điểm slot được nhả; có mặt cho seat released và bỏ qua khi còn active |
| `durationMs` | số nguyên milliseconds | Thời gian không âm seat giữ slot của nó: tới `releasedAt` khi released, tới `asOf` khi active |
| `usage` | object | Usage quy cho slot này; bỏ qua hoàn toàn khi không ai báo usage cho nó |

Thứ tự ưu tiên khi suy ra role là: role của chính dispatch; `lead` khi `seatId` đúng bằng `lead`; role không rỗng mới nhất được báo trong usage; `scout`, `verifier` hoặc `reviewer` khi `seatId` đúng bằng role đó hoặc bắt đầu bằng role đó theo sau là `-`; nếu không thì chuỗi rỗng. `model` ưu tiên model không rỗng của dispatch hơn usage report. `driverId` ưu tiên driver không rỗng của slot hơn usage report. Giá trị không rỗng mới nhất của usage report thắng trong tầng của nó.

Usage report không mang slot id. Core quy mỗi report của một `(task, host, seat, lease epoch)` cho đúng một slot: slot mới nhất của tuple đó đã bắt đầu khi report được ghi nhận, hoặc slot đầu tiên khi report có trước mọi slot. Vì vậy một report không bao giờ bị tính hai lần; một report chỉ đến sau khi slot sau của cùng tuple đã bắt đầu được quy cho slot sau đó vì sổ không thể phân biệt chúng.

Một object `usage` có mặt có các trường:

| Trường | Kiểu | Ý nghĩa |
|---|---|---|
| `source` | string | `reported` khi ít nhất một report được quy cho seat mang số liệu đã báo; `unavailable` khi có report nhưng không report nào mang số liệu đã báo |
| `inputTokens` | integer | Tổng input token đã báo; chỉ có mặt với `source: "reported"` |
| `outputTokens` | integer | Tổng output token đã báo; chỉ có mặt với `source: "reported"` |
| `cacheReadTokens` | integer | Tổng cache-read token đã báo; chỉ có mặt với `source: "reported"` |
| `cacheWriteTokens` | integer | Tổng cache-write token đã báo; chỉ có mặt với `source: "reported"` |
| `totalTokens` | integer | Tổng của bốn trường token; chỉ có mặt với `source: "reported"` |
| `costUsd` | number | Tổng giá trên các usage report được quy cho seat. Với `source: "reported"`, có mặt khi mọi report đó đều có giá; bỏ qua khi bất kỳ report nào không có giá |

Các phân biệt zero/unknown là một phần của contract:

- không có member `usage` nghĩa là không ai báo về seat đó;
- `usage: { "source": "unavailable" }` nghĩa là usage được báo là unavailable và không mang số liệu — các trường số vắng mặt, không bao giờ là zero;
- với `source: "reported"`, cả bốn trường token và `totalTokens` đều có mặt ngay cả khi chúng thật sự là `0`;
- `costUsd: 0` là một giá bằng không thật sự được báo, còn `costUsd` vắng mặt nghĩa là chi phí chưa biết và không bao giờ là miễn phí.

Mỗi phần tử `hosts[]` có các trường:

| Trường | Kiểu | Ý nghĩa |
|---|---|---|
| `hostId` | string | Host id |
| `label` | string | Nhãn host dành cho con người |
| `status` | string | Trạng thái hiệu lực: `online`, `draining`, `partitioned` hoặc `dead` |
| `draining` | boolean | Cờ drain đang lưu của host |
| `quotaUsed` | integer | Số slot active trên host trên mọi project |
| `quotaLimit` | integer | Năng lực slot đã cấu hình |
| `quotaIdle` | integer | Chỗ còn lại cho seat mới: `max(quotaLimit-quotaUsed, 0)` chỉ khi host hiệu lực là `online` và không draining; nếu không thì `0` |

Thứ tự ưu tiên của trạng thái host hiệu lực là `dead` trên `partitioned` trên `draining` trên `online`. Vì vậy một host draining, partitioned hoặc dead báo `quotaIdle: 0` ngay cả khi `quotaUsed` dưới `quotaLimit`; một host online vượt quota cũng báo `0`. Năng lực là sống và toàn cục, không bị lọc bởi project, task, state hay thời gian.

### 11.4 Cảnh báo Text Không tin cậy

> **Cảnh báo — text không tin cậy:** `seatId` và mọi chuỗi do host cung cấp — `hostId`, `label` của host, `role`, `driverId` và `model` — là text không tin cậy đối với client. Chúng có thể chứa escape terminal, newline, NUL hoặc ký tự điều khiển khác, ký tự điều khiển hai chiều, HTML, markup, hoặc text giả dạng gây hiểu nhầm. Việc được encode như string JSON không làm giá trị trở nên an toàn trong terminal, shell, HTML, Markdown hay ngữ cảnh hiển thị UI.
>
> Client CLI BẮT BUỘC làm sạch hoặc escape ký tự điều khiển trước khi in các giá trị này. Client web và UI khác BẮT BUỘC escape chúng và hiển thị như plain text — không bao giờ thực thi chúng, nội suy chúng vào shell, hoặc diễn giải chúng như HTML, Markdown hay một ngôn ngữ markup khác. Coi chúng như identifier, lệnh hoặc markup đáng tin là một lỗ hổng injection phía client.

Bộ hiển thị text `wolong seats` đã triển khai tuân theo quy tắc này bằng cách escape các rune không in được và ký tự điều khiển trong chuỗi do server cung cấp. `--json` in JSON API thô để máy tiêu thụ; mọi client hiển thị hoặc in lại giá trị từ đó vẫn chịu trách nhiệm escape phù hợp ngữ cảnh.

### 11.5 Contract CLI

Lệnh đã triển khai là:

```text
wolong seats [--project ID] [--host ID] [--task ID] [--state active|released|all] [--since UNIX_MS] [--limit N] [--cursor C] [--json]
```

Lệnh dùng token Operator API, không nhận positional argument, và chuyển tiếp các filter của nó tới `GET /v1/seats`. `--state` phải là `active`, `released` hoặc `all` (mặc định là `all`); `--since` phải là giá trị Unix millisecond không âm (`0` nghĩa là không giới hạn); `--limit` có thể là `1..500`, còn `0` hoặc bỏ trống nghĩa là mặc định server `100` và không được gửi thành `limit=0`; `--cursor` tiếp tục sau một `nextCursor` trước đó. CLI kiểm tra các flag này trước khi gọi API.

Không có `--json`, lệnh in một mục `HOSTS` rồi một mục `SEATS`, mới nhất trước. State của một seat chỉ đọc được hiển thị kèm hậu tố ` ro`. Cách hiển thị token và chi phí giữ đúng phân biệt unknown/zero của contract: không có usage report in `-`; usage unavailable in token `n/a` và chi phí `unknown`; usage đã báo nhưng chưa có giá in chi phí `unknown`; một giá bằng không đã báo in `$0.0000`. Khi có `nextCursor`, output text kết thúc bằng dòng tiếp tục `more: --cursor ...`. Có `--json`, lệnh in JSON `SeatsResponse` thô như nhận được, thêm newline cuối khi response chưa có.
