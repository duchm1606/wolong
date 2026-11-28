# Wolong — Đặc tả Canonical Connector Contract (`v1`)

> **Trạng thái:** Đặc tả thiết kế khởi tạo repo (`schemaVersion: 1`)
> **Bản chuẩn tiếng Anh:** [`docs/CONNECTOR-CONTRACT.md`](../CONNECTOR-CONTRACT.md)
> **Tài liệu liên quan:** [`CONCEPT.md`](CONCEPT.md) · [`PRD.md`](PRD.md) · [`VIEW-PROJECTION.md`](VIEW-PROJECTION.md)

---

## 1. Bất biến Thiết kế: Lõi Không Rẽ Nhánh Theo Tên Hệ thống Ngoài

Tương tự cách Wolong Core không rẽ nhánh theo tên coding-agent harness, **Wolong Core tuyệt đối không rẽ nhánh theo tên bất kỳ nền tảng bên ngoài nào** (không có `if jira`, `if slack`, `if github` hay `if telegram` trong lõi — Core chỉ lưu `connectorType` như metadata đục để định tuyến và audit).

Mọi giao tiếp giữa Wolong Core và thế giới bên ngoài đi qua một **Canonical Connector Contract 2 chiều** chặt chẽ:

- **Connector sở hữu:** giao thức nền tảng, xác minh chữ ký webhook, credential nền tảng (qua secret reference), cơ chế rate-limit/backoff của nhà cung cấp, bất biến đơn-poller (vd: Telegram long-polling), chuẩn hóa payload thô thành phong bì inbound chuẩn, và chuyển intent outbound chuẩn thành lời gọi API bản địa.
- **Core sở hữu:** khử trùng lặp đầu vào, lọc echo qua biên nhận outbound, gắn sự kiện vào đúng task, khớp xác định text với lựa chọn, ánh xạ danh tính & kiểm tra thẩm quyền chốt quyết định, chuyển trạng thái sổ, một tiếng nói outbound duy nhất và chính sách định tuyến.
- **Phép thử Độc lập:** Thêm một dự án Jira hoặc workspace Slack mới chỉ là thêm một **`ConnectionBinding`** lúc runtime (0 dòng code, 0 restart Core). Gỡ một connector không bao giờ làm mất state bền của Core.

---

## 2. Ba Thực thể Cốt lõi: `ConnectorType`, `CapabilityManifest` và `ConnectionBinding`

### 2.1 `ConnectorType` & `CapabilityManifest`
Mỗi bộ adapter khai báo tĩnh `CapabilityManifest` mô tả năng lực tiếp nhận, các action outbound hỗ trợ, và **từng action cụ thể nào là idempotent hay đối chiếu được**:

```json
{
  "schemaVersion": 1,
  "connectorType": "slack",
  "version": "1.0.0",
  "transport": "webhook",
  "inboundKinds": [
    "decision_reply",
    "human_chat_turn",
    "work_updated"
  ],
  "outboundCapabilities": [
    "deliver_decision",
    "mirror_decision_status",
    "post_comment",
    "update_message"
  ],
  "supportsStructuredChoices": true,
  "idempotentActions": [
    "update_message",
    "mirror_decision_status"
  ],
  "reconcilableActions": [
    "deliver_decision",
    "post_comment"
  ],
  "singlePollerScope": null
}
```

- `transport`: `"webhook" | "poll" | "stream" | "hybrid"`
- `idempotentActions`: danh sách tường minh các action outbound an toàn cho retry tự động khi timeout/crash (vd: `upsert_status_card` có thể idempotent trong khi `post_comment` thì không).
- `reconcilableActions`: các action mà connector có thể truy vấn nhà cung cấp để xác nhận lượt gửi trước đã lên chưa trước khi gửi lại.
- `singlePollerScope`: `null` cho webhook stateless, hoặc `"bot_credential"` (vd: Telegram long-polling, nơi **tối đa chỉ có 1 poller hoạt động trên mỗi bot token thực**, bất kể bao nhiêu project dùng chung bot đó).

### 2.2 `ConnectionBinding`
Đơn vị cấu hình runtime gắn một tenant/workspace/project/kênh cụ thể bên ngoài vào một phạm vi project của Wolong:

```json
{
  "schemaVersion": 1,
  "connectionId": "conn_jira_core_app",
  "connectorType": "jira",
  "projectId": "proj_core_app",
  "enabled": true,
  "externalTenantId": "acme.atlassian.net",
  "scope": {
    "projectKeys": ["CORE"],
    "labelFilter": null
  },
  "credentialRef": "secret://org/connectors/jira/core-app",
  "rateLimit": {
    "maxRequestsPerMinute": 60,
    "burst": 10
  },
  "circuitBreaker": {
    "consecutiveFailures": 5,
    "cooldownSec": 120
  },
  "role": {
    "primaryDecisionChannel": false,
    "mirrorDecisionStatus": true
  }
}
```

**Đảm bảo Bất biến & Cô lập:**
- **Bộ ba `(connectorType, externalTenantId, projectId)` là bất biến suốt vòng đời của một `connectionId`.** Đổi tenant hoặc project mục tiêu bắt buộc tạo `connectionId` mới để các reply đang nằm trong hàng đợi không bao giờ bị tra sai bảng danh tính của tenant khác.
- Mỗi `connectionId` có hàng đợi bền riêng, bộ giới hạn tải riêng, circuit breaker riêng và `credentialRef` riêng.
- Lỗi `429` hay hết hạn credential ở `conn_A` chỉ ảnh hưởng `conn_A`; không bao giờ làm đói `conn_B` hay khiến hệ bỏ qua bước kiểm tra quyền.
- Credential chỉ được giải mã trong runtime của Connector (hoặc egress proxy); Core, Main Bot, Lead và Peer không bao giờ thấy token thô.

---

## 3. Hợp đồng Inbound (Connector → Core)

Mọi thông điệp đầu vào đi qua **biên ingest bền vững** của Core. Connector **BẮT BUỘC** xác minh chữ ký nền tảng và lưu bền phong bì chuẩn vào hàng đợi ingest của Core **trước khi trả HTTP `200`/`202`** cho nhà cung cấp (đáp ứng giới hạn ack nghiêm ngặt như 3 giây của Slack).

Chỉ tồn tại đúng **3** loại phong bì inbound chuẩn.

### 3.1 `NormalizedSignal`
Đại diện cho một sự kiện công việc hoặc vòng đời bên ngoài.

```json
{
  "schemaVersion": 1,
  "envelopeType": "NormalizedSignal",
  "connectionId": "conn_github_core_app",
  "sourceEventId": "gh_delivery_9f2a4c",
  "externalMessageId": "comment_9812734",
  "originDeliveryKey": null,
  "occurredAt": "2026-11-24T10:12:00Z",
  "receivedAt": "2026-11-24T10:12:01Z",
  "externalRef": {
    "kind": "pull_request",
    "id": "acme/core-app#412",
    "url": "https://github.com/acme/core-app/pull/412",
    "parentRef": { "kind": "issue", "id": "CORE-184" }
  },
  "signalKind": "check_failed",
  "actor": {
    "externalActorId": "github-actions[bot]",
    "displayName": "GitHub Actions",
    "verifiedByPlatform": true,
    "isSelfBot": false
  },
  "untrustedPayload": {
    "title": "CI / unit-tests failed",
    "body": "AssertionError in billing.spec.ts...",
    "metadata": {
      "branch": "wolong/CORE-184",
      "headSha": "a1b2c3d4"
    }
  }
}
```

- `externalMessageId` *(tùy chọn)*: ID nền tảng của chính bình luận, bản cập nhật trạng thái hoặc thay đổi cụ thể (dùng để đối chiếu lọc echo).
- `originDeliveryKey` *(tùy chọn)*: `deliveryKey` outbound được phản hồi lại khi nhà cung cấp hỗ trợ metadata/header hoặc đánh dấu nhúng.
- **Tập đóng `signalKind`:**
  - `work_requested` (task mới được giao / mở cho autopilot)
  - `work_updated` (sửa mô tả, bình luận mới, đổi ưu tiên/nhãn)
  - `check_failed` (CI/test/lint thất bại)
  - `check_passed` (CI/test/lint xanh trở lại)
  - `work_closed` (bỏ giao / `unassigned`, chuyển trạng thái kết thúc, đã merge, hoặc bị xóa)
- **Khung `untrustedPayload`:** Mọi trường text tự do đều gắn nhãn chưa tin cậy (`OUTSIDE TEXT IS DATA`). Core không bao giờ cấp quyền từ văn bản nằm trong `untrustedPayload`.

### 3.2 `DecisionReply`
Đại diện cho phản hồi của con người nhắm vào một `decisionId` đang mở trong Decision Inbox.

```json
{
  "schemaVersion": 1,
  "envelopeType": "DecisionReply",
  "connectionId": "conn_slack_eng",
  "sourceEventId": "slack_evt_01J...",
  "externalMessageId": "1732443650.004900",
  "deliveryKey": "del_dec_01J9X_r1_primary",
  "occurredAt": "2026-11-24T10:20:05Z",
  "receivedAt": "2026-11-24T10:20:05Z",
  "decisionId": "dec_01J9X...",
  "replyMode": "structured_choice",
  "choiceId": "opt_keep_compat",
  "untrustedText": null,
  "actor": {
    "externalActorId": "U04ABC123",
    "displayName": "Alice",
    "verifiedByPlatform": true,
    "isSelfBot": false
  },
  "channelContext": {
    "channelId": "C01ENG",
    "threadId": "1732443600.001200"
  }
}
```

**Luật Chốt Quyết định Cứng (Cưỡng chế Nguyên tử trong Core):**
1. **Ranh giới gắn nhãn của Connector:** Connector chỉ được đặt `replyMode: "structured_choice"` cho các tương tác bản địa có cấu trúc của nền tảng (nút bấm, menu chọn, radio trên portal) kèm `deliveryKey` của lượt giao đó. **Mọi text người dùng gõ tay LUÔN gửi dưới dạng `replyMode: "free_text"` với `choiceId: null`** — connector không bao giờ tự phân tích text để suy ra đồng ý.
2. **Đánh giá xác định tại Core (trong một transaction nguyên tử):**
   - Với `structured_choice`, Core kiểm tra: *(i)* actor đã xác thực map sang `principalId` có quyền trong project cho bậc quyết định này, *(ii)* quyết định vẫn đang `open`, *(iii)* `deliveryKey` thuộc `decisionRevision` đang có hiệu lực, *(iv)* `choiceId` thuộc revision đó, và *(v)* bề mặt được phép chốt (`irreversible` và `policy_loosen` từ chối chốt qua chat, bắt buộc phiên Operator API xác thực của `human` principal).
   - Với `free_text`, chỉ Core mới được khớp xác định text trần (vd: `"2"`, không kèm điều kiện phụ) với lựa chọn đã chào của revision hiện hành. Mọi text tự do có kèm điều kiện hoặc bình luận (vd: *"ok phương án 2 nhưng bỏ phần migration"*) **không bao giờ chốt lựa chọn cũ**: Core ghi làm dữ liệu sửa đổi chưa tin cậy trong khi giữ `decisionId` mở để Lead đề xuất lựa chọn có cấu trúc mới (`opt_2_prime`, tăng `decisionRevision`) cho người duyệt xác nhận một chạm.
3. **Hết hạn không bao giờ tự áp `defaultChoiceId`:** Khi qua `expiresAt` mà chưa có phán quyết hợp lệ, quyết định vẫn giữ `open` (không tự đóng theo mặc định) và Core phát cảnh báo hết hạn rõ ràng.
4. **Chốt đúng 1 lần theo thứ tự commit sổ & Yêu cầu Sửa đổi (Amendment):** Quyết định đóng **đúng một lần** theo thứ tự commit vào sổ Core — không bao giờ theo timestamp của nền tảng ngoài. Mọi reply đến muộn hoặc trái ngược luôn nhận phản hồi rõ: *"Không áp dụng: quyết định đã chốt là `<choice>` bởi `<principal>` qua `<channel>`."* Muốn đổi quyết định đã đóng phải mở một **amendment** — định nghĩa là một bản ghi quyết định mới thay thế quyết định cũ, được mở qua Operator API bởi principal có thẩm quyền (và gửi tới Lead như input mới).

### 3.3 `HumanChatTurn`
Tin nhắn hội thoại chủ động gửi tới **Main Bot** (kênh pull), tách biệt hoàn toàn với luồng tín hiệu công việc tự động để các câu hỏi hội thoại không vô tình sinh Lead hay vượt quota.

```json
{
  "schemaVersion": 1,
  "envelopeType": "HumanChatTurn",
  "connectionId": "conn_slack_eng",
  "sourceEventId": "slack_msg_01J...",
  "externalMessageId": "1732443900.000100",
  "occurredAt": "2026-11-24T10:25:00Z",
  "actor": {
    "externalActorId": "U04ABC123",
    "verifiedByPlatform": true,
    "isSelfBot": false
  },
  "conversationKey": "C01ENG:1732443900.000100",
  "untrustedText": "CORE-184 đang bị kẹt ở điểm nào?"
}
```

---

## 4. Hợp đồng Outbound (Core → Connector)

Core ghi mọi intent outbound vào **Transactional Outbox** đồng thời trong cùng transaction đổi trạng thái sổ, đánh khóa bởi `deliveryKey` bất biến.

### 4.1 `DecisionDelivery`
Gửi gói `needs_decision` hoặc `blocked` tới kênh chính (hoặc mirror trạng thái sang kênh phụ).

```json
{
  "schemaVersion": 1,
  "intentType": "DecisionDelivery",
  "deliveryKey": "del_dec_01J9X_r1_primary",
  "connectionId": "conn_slack_eng",
  "deliveryRole": "primary",
  "decisionId": "dec_01J9X...",
  "decisionRevision": 1,
  "taskId": "task_CORE-184",
  "escalationKind": "needs_decision",
  "authorityTier": "routine",
  "summary": "Có giữ tương thích payload webhook v1 cũ không?",
  "evidence": [
    "tests/webhook.spec.ts:84 đang kiểm tra các trường v1 cũ",
    "Mô tả CORE-184 chỉ nêu schema v2"
  ],
  "choices": [
    { "choiceId": "opt_keep_compat", "label": "1. Giữ tương thích v1 (khuyến nghị)" },
    { "choiceId": "opt_drop_v1", "label": "2. Bỏ v1, cập nhật lại test lỗi" }
  ],
  "defaultChoiceId": "opt_keep_compat",
  "costOfWaiting": "Chặn merge PR; phần dọn migration độc lập vẫn chạy tiếp.",
  "portalUrl": "https://portal.example.com/decisions/dec_01J9X...",
  "target": {
    "channelId": "C01ENG",
    "threadId": "1732443600.001200"
  },
  "expiresAt": "2026-11-25T10:15:00Z",
  "isRetry": false
}
```

- Khi `authorityTier` là `"irreversible"` hoặc `"policy_loosen"`, connector chat chỉ hiển thị tóm tắt + link `portalUrl`, **không** gắn nút chốt tương tác.
- `deliveryRole` nhận một trong `"primary" | "mirror" | "fallback"`. Một lượt giao `"fallback"` nhắm tới kênh phụ cho cùng `decisionRevision` và là prompt có thể thao tác cùng với `primary`; `"mirror"` vẫn chỉ đọc tuyệt đối.
- Khi `deliveryRole` là `"mirror"`, connector chỉ hiển thị trạng thái chỉ đọc (và cập nhật `"Đã chốt"` khi đóng).
- Khi quyết định đóng, mỗi prompt mirror hoặc fallback đã được giao đều được cập nhật thành `"Closed"`.

### 4.2 `ExternalWriteback`
Thực thi ghi ngược có kiểm soát capability lên hệ thống ngoài mà không lộ API nhà cung cấp cho Core.

```json
{
  "schemaVersion": 1,
  "intentType": "ExternalWriteback",
  "deliveryKey": "wb_task_CORE-184_status_4",
  "connectionId": "conn_jira_core_app",
  "action": "upsert_status_card",
  "externalRef": { "kind": "issue", "id": "CORE-184" },
  "payload": {
    "canonicalState": "parked_needs_decision",
    "headline": "Đang chờ quyết định tương thích ngược (dec_01J9X)",
    "bodyMarkdown": "...",
    "artifacts": [
      { "label": "Draft PR #412", "url": "https://github.com/acme/core-app/pull/412" }
    ]
  }
}
```

- **Tập đóng `action`:** `post_comment`, `upsert_status_card`, `transition_state`, `attach_artifact`, `update_message`.
- Cập nhật `"Closed"` của prompt là một `ExternalWriteback{action: "update_message"}` có `externalRef` nhắm vào `externalMessageId` của prompt mirror/fallback đã được giao.
- Connector tự dịch `canonicalState` sang trạng thái bản địa của nền tảng dựa theo cấu hình `ConnectionBinding`.

### 4.3 `DeliveryReceipt` (Connector → Core)
Mọi lượt gửi outbound trả về biên nhận được lưu bền trong sổ Core:

```json
{
  "schemaVersion": 1,
  "deliveryKey": "del_dec_01J9X_r1_primary",
  "connectionId": "conn_slack_eng",
  "status": "delivered",
  "externalMessageId": "1732443612.004400",
  "externalThreadId": "1732443600.001200",
  "attemptedAt": "2026-11-24T10:15:02Z",
  "error": null
}
```

- **Giá trị `status`:** `"delivered" | "retryable_error" | "permanent_error" | "delivery_uncertain"`
- **`retriesStopped`** (boolean tùy chọn, được lược bỏ khi false): đặt trên biên nhận `delivery_uncertain` khi worker dừng retry mù cho một `ExternalWriteback` có action không idempotent cũng không đối chiếu được (§5.2.2).

---

## 5. Echo ≠ Duplicate, Cửa sổ Crash và Trạng thái `delivery_uncertain`

### 5.1 Echo ≠ Duplicate (Bao gồm Race Webhook đến trước Receipt)
- **Duplicate:** nhiều bản sao của *cùng một* webhook nguồn (vd: 3 replica hoặc Slack retry). Chặn tại Ingress Ledger của Core theo `(connectionId, sourceEventId)`.
- **Echo:** một sự kiện *hoàn toàn mới* do nền tảng phát ra sau khi connector của Wolong vừa đăng bình luận hoặc cập nhật trạng thái (có `sourceEventId` mới).
  - **Đối chiếu chính:** Core so khớp `externalMessageId` hoặc `originDeliveryKey` đến với các `DeliveryReceipt` đã lưu trong sổ.
  - **Chặn race đến trước receipt:** Vì webhook nguồn có thể về *trước* khi connector ghi xong `DeliveryReceipt`, mọi sự kiện có `actor.isSelfBot == true` chưa khớp receipt được lưu làm bằng chứng quan sát không kích hoạt — không bao giờ mở việc mới hay đánh thức Lead.
  - **Không bao giờ bỏ qua cả thread** chỉ vì bot mở nó — bình luận tiếp theo trong thread có thể là quyết định thật của con người.

### 5.2 Timeout Outbound & Crash trước khi ghi Receipt (`delivery_uncertain`)
Đã quyết, Đã gửi và Đã nhận là ba sự kiện riêng biệt. Một lượt gửi outbound bị đánh dấu **`delivery_uncertain`** cả khi timeout **lẫn** khi connector worker bị crash/restart giữa lúc đang gửi mà chưa kịp ghi receipt:

1. **`DecisionDelivery`**: Ưu tiên **at-least-once (chấp nhận gửi trùng)** với `isRetry: true` và cùng `deliveryKey`/`decisionId`. Vì Core chốt đúng 1 lần theo *lựa chọn hợp lệ đầu tiên thắng*, bấm lặp vô hại, còn bỏ sót sẽ treo task vô hạn.
2. **`ExternalWriteback`**: Chỉ retry tự động khi `action` nằm trong `CapabilityManifest.idempotentActions`, hoặc sau khi đối chiếu (với `reconcilableActions`) xác nhận chắc chắn lượt trước chưa lên. Ngược lại **dừng retry mù** và hiển thị `delivery_uncertain` để kiểm tra/đối chiếu.
3. **Fallback có kiểm soát:** Nếu kênh chính vẫn lỗi hoặc `delivery_uncertain` quá ngưỡng trước hạn, Core có thể phát thêm `DecisionDelivery` dự phòng cho **cùng `decisionRevision`** trên kênh phụ. Nhờ luật đóng một lần theo thứ tự commit trên toàn bộ lượt giao của revision đó, người duyệt bấm trên kênh nào cũng an toàn (`deliveryKey` cũ chỉ hết hiệu lực khi quyết định đóng hoặc tăng `decisionRevision` qua amendment). Prompt dự phòng này mang `deliveryRole: "fallback"`.

---

## 6. Ánh xạ Danh tính & Phân quyền Xuyên Kênh

Trách nhiệm định danh chia rõ cho 3 nơi:

| Trách nhiệm | Chủ sở hữu | Quy tắc |
|---|---|---|
| Chứng thực tài khoản ngoài `U` thực sự gửi sự kiện trong workspace `W` | **Connector** | Xác minh chữ ký webhook / token nền tảng |
| Tạo liên kết `(connectorType, externalTenantId, externalActorId) ↔ principalId` | **Portal ngoài / Admin CLI** | Xếp vào hướng **Loosen**: tự liên kết đòi hỏi chứng minh quyền sở hữu tài khoản ngoài (vd: OAuth/challenge); nếu không chỉ admin `human` đã xác thực mới được gán kèm audit log — **không bao giờ qua chat**, không tự nối theo trùng tên hay trùng email |
| Lưu liên kết & cưỡng chế quyền chốt quyết định | **Wolong Core** | Core tự phân giải `principalId` độc lập với Portal để quyết định thường qua chat vẫn chạy khi Portal sập |

Tài khoản chưa liên kết chỉ có thể cung cấp thông tin tham khảo (untrusted), không bao giờ chốt được `needs_decision`.

---

## 7. Đóng gói v1 & Ngưỡng Tách Service khi Scale

- **Đóng gói mặc định v1:** Chạy chung các adapter trong một **Shared Connector Worker Process** (chạy tiến trình tách riêng với Core, giao tiếp hoàn toàn qua contract này, mỗi `connectionId` có hàng đợi bền, rate-limiter và circuit breaker riêng). Không dựng Kafka hay 1 pod cho mỗi plugin ngay ở v1.
- **Nền tảng đơn-poller (vd: Telegram):** Ưu tiên webhook mode khi có ingress công khai. Nếu phải long-polling:
  - Cưỡng chế **đúng 1 poller đang chạy trên mỗi bot token thực** (leader lease có epoch khóa theo hash bot token, không theo project).
  - **Bàn giao checkpoint theo epoch:** Chỉ chủ giữ lease epoch hiện hành mới được tăng/ghi offset bền của bot; poller mất lease phải ngừng gọi lượt poll kế tiếp; poller mới nối tiếp đúng từ offset bền sau các update đã ingest đầy đủ.
- **Ngưỡng tách Connector thành Service/Pod độc lập:** Chỉ tách khi quan sát thấy ít nhất 1 trong 3 điều kiện thật:
  1. Restart/deploy của Shared Worker Pool làm trễ inbound vượt cửa sổ retry của nhà cung cấp.
  2. Burst hay `429` từ một connection làm trễ SLO của connection khác dù đã tách hàng đợi.
  3. Cần scale nhiều replica độc lập hoặc cô lập credential ở mức process (vd: miền bảo mật khác / tổ chức thứ hai).

---

## 8. Khối xây dựng HTTP Webhook Ingress bền, đã triển khai (M9)

### 8.1 Ranh giới từ Xác minh tới Ack bền

`internal/connector` hiện có một khối xây dựng HTTP webhook ingress độc lập vendor. Một connector lắp nó từ bốn phần hẹp: `WebhookVerifier` (xác thực đúng raw body), `WebhookNormalizer` (dịch payload đã xác minh thành `NormalizedSignal` chuẩn), `WebhookIngestQueue` bền, và connector `Client` chỉ được drainer bất đồng bộ dùng. `NewHMACSHA256Verifier` là helper trung lập vendor đi kèm cho sơ đồ HMAC-SHA256 phổ biến; nó nhận hex thường hoặc hoa với prefix `sha256=` tùy chọn không phân biệt hoa thường, và so chữ ký trong thời gian hằng.

`WebhookIngress.ServeHTTP` cố ý tách khỏi Core. Với một `POST`, nó:

1. giới hạn kích thước raw body (mặc định `1 MiB`) và áp deadline tổng của ack (mặc định `2s`) cho chính lần đọc body cũng như phần công việc ack sau đó;
2. xác minh chữ ký trên đúng byte body;
3. normalize và validate hình dạng `NormalizedSignal` chuẩn;
4. enqueue tín hiệu một cách bền; và
5. chỉ sau đó trả HTTP `202` với `{"status":"accepted"}`.

Đường ack không bao giờ gọi Core. Input bị từ chối không bao giờ được persist: thiếu chữ ký là `401`, chữ ký sai là `403`, body quá lớn là `413`, input sau normalize malformed là `400`, còn vượt ngân sách ack hoặc lỗi persistence bền là `503`. Một body bị chậm hoặc đứng quá deadline ack sẽ nhận `503` trong ngân sách đó và không persist dữ liệu partial nào. Nếu cancellation xảy ra sau khi record đã fsync, handler vẫn có thể trả `503`; record đã an toàn sẽ được giao sau và retry của provider được Core khử trùng.

### 8.2 Hàng đợi bền và Drainer bất đồng bộ

`FileIngestQueue` là implementation hàng đợi bền đi kèm: một file JSON cho mỗi record trong một thư mục cục bộ riêng. Mỗi enqueue ghi file tạm, fsync nội dung, rename nguyên tử vào vị trí cuối, rồi fsync thư mục trước khi trả về. Acknowledgement xóa file record và fsync thư mục. Quarantine trước hết ghi record gốc cùng lý do bị từ chối và timestamp thành một envelope JSON đã fsync dưới `quarantine/`, rồi xóa record active và fsync cả hai thư mục, nên crash có thể nhân đôi bằng chứng nhưng không thể âm thầm làm mất nó. Mở lại queue sẽ khôi phục mọi record active chưa acknowledge, giữ nguyên bằng chứng đã quarantine, và loại các ghi tạm chưa hoàn chỉnh. Queue an toàn cho nhiều goroutine trong một process; đúng một process được sở hữu một thư mục queue tại một thời điểm.

`WebhookIngress.Run` / `DrainOnce` là phần duy nhất nói chuyện với Core. Nó đọc record chưa acknowledge theo thứ tự cũ trước (batch mặc định `100`) và post từng signal tới `POST /v1/ingress/signals` qua connector client. Một record chỉ được acknowledge sau khi Core trả thành công, nhờ đó giữ thứ tự FIFO theo từng connection và giao at-least-once. Chỉ các lỗi từ chối permanent theo đúng signal của Core — HTTP `400` và `422` — mới được ghi bền vào `quarantine/` cùng lý do thay vì bị retry hay bỏ đi, và việc drain tiếp tục với các record sau để một signal invalid không thể chặn connection đó. Các lỗi từ chối về trạng thái connection và credential (HTTP `401`, `403`, và `404`) vẫn ở active queue để retry giống hệt lỗi transport hoặc context và HTTP `408`, `429`, hoặc `5xx`, vì cùng signal đó có thể được chấp nhận sau khi connection được bật lại, binding đúng, hoặc cấp credential đúng. Trong một lượt drain, một lỗi transient chỉ tạm dừng `connectionId` của record đó: các record sau của cùng connection vẫn nằm trong hàng phía sau nó theo FIFO, còn record của các connection khác tiếp tục drain trong cùng lượt, nhờ đó một connection bị disable không head-of-line block các connection khỏe. Một lượt drain forward tối đa một batch record, và các record bị giữ lại phía sau một connection đang tạm dừng không tiêu tốn batch đó: khi cả một trang bị giữ lại, drainer đọc trang kế tiếp của hàng đợi (tối đa `10` trang mỗi lượt), nhờ đó một connection đang tạm dừng với cả một batch record cũ nhất không thể làm đói các connection khỏe xếp phía sau nó, trong khi các record của chính nó vẫn nằm trong hàng theo đúng thứ tự ban đầu. Một lượt drain thực hiện tối đa `3` lần thử forwarding liên tiếp cho một record khi gặp lỗi transient (timeout mỗi lần mặc định `10s`), còn drain lỗi retry theo backoff mũ (mặc định ban đầu `200ms`, cap `5s`) và không bao giờ vĩnh viễn bỏ một record transient. Ingress ledger của Core khử trùng retry trên `(connectionId, sourceEventId)`.

Đây là khối xây dựng cho implementation connector, không phải vendor logic nằm trong Core: `wolong serve` vẫn chỉ expose ingress API chuẩn, còn connector của từng vendor tự cung cấp verifier chữ ký và normalizer quanh ranh giới bền này. Core tiếp tục không biết gì về header webhook riêng của vendor, hình dạng payload, credential hay quy tắc retry riêng.
