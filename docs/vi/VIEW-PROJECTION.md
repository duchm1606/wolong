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

---

## 6. Write-Through HTTP Operator & Config API (Không Polling)

**Bất biến Xác thực Người dùng cuối:** Portal ngoài BẮT BUỘC chuyển tiếp credential đã xác thực của người dùng cuối tới Core. Service account của chính portal (`principalKind: "service"`) **không bao giờ** được coi là `human` principal cho quyết định thẩm quyền cao, nới policy hay `declare_dead`.

1. **Đọc & Thông báo Làm mới (Tối giản v1):**
   - `GET /v1/view` → snapshot `ViewDoc` đầy đủ theo principal (hỗ trợ `If-None-Match: <snapshotEtag>`).
   - `GET /v1/view/events` (SSE) → tín hiệu `view_changed` gọn nhẹ giới hạn theo project của người gọi; client làm mới qua `GET /v1/view` (không cần giao thức vá delta xuyên project ở v1).
   - `GET /v1/tasks/{taskId}/tail` → `TailView`.
   - `GET /v1/config/{routing|policy|connections|identity-bindings}` → trả về `configRev` hiện tại, cấu hình đang có hiệu lực và mọi thay đổi đang chờ ranh giới kế tiếp.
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
| `wolong tail <task\|seat> [-f]` | Xem dòng hoạt động `TailView` rút gọn | Đọc (theo phạm vi project) |
| `wolong why <task\|decision>` | Giải thích chính xác cổng/sàn/quota/quyền nào đang chặn | Đọc |
| `wolong doctor` | Chỉ ra task kẹt, partition đóng băng, `delivery_uncertain`, process/worktree mồ côi | Đọc |
| `wolong decide <decisionId> --choice <id>` | Chốt quyết định đang mở từ terminal (thường hoặc thẩm quyền cao break-glass) | `human` Principal AuthZ |
| `wolong stop <task>` / `wolong drain <host>` | Yêu cầu dừng / rút tải host (hiển thị `stop_requested` tới khi host xác nhận) | `human` Operator |
| `wolong host declare-dead <host> --reason "..."` | Thu hồi lease break-glass trên host mất liên lạc (`lease_revoked_unconfirmed`) | `human` Operator (ghi audit) |
