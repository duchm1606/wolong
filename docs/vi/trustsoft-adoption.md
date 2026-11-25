# Ví dụ Áp dụng #1 — Bản thiết kế Tích hợp Trustsoft

> **Mục đích:** Minh họa cách một tổ chức (**Trustsoft**) áp dụng **lõi OSS Wolong trung lập** để thay thế bridge dispatcher đơn lẻ cũ mà **không phải sửa lõi Wolong**.
> **Lưu ý Vệ sinh OSS:** Các hostname nội bộ, tên repository riêng tư và đường dẫn secret đã được ẩn danh thành placeholder (`<org-portal-host>`, `proj-alpha`, `proj-beta`) để giữ sạch lịch sử git công khai.
> **Bản chuẩn tiếng Anh:** [`docs/examples/trustsoft-adoption.md`](../examples/trustsoft-adoption.md)

---

## 1. Tổng quan Kiến trúc: Lõi OSS + Connector & Portal của Tổ chức

<p align="center">
  <img src="../assets/trustsoft-adoption.svg" alt="Tổng quan tích hợp Reference Adopter #1 với Jira, GitHub, Slack/Telegram, Wolong Shared Connector Worker, Org Intake Portal, Break-Glass CLI và Cloud + Local VM Hosts" width="100%">
</p>

---

## 2. Ánh xạ Vai trò: Giữ gì, Đổi gì, Bỏ gì

| Thành phần cũ | Vai trò trong Kiến trúc Wolong | Hành động |
|---|---|---|
| **Org Intake Portal** (`https://<org-portal-host>`) — Web UI & AuthN | **External Portal Client** vẽ từ `ViewDoc v1` của Wolong (tickets, Decision Inbox, host quotas, sức khỏe connector) | **Giữ & Nâng cấp:** chuyển màn hình cấu hình routing seat sang ghi xuyên Core Config API (chuyển tiếp credential `human` của người dùng cuối); thêm màn hình liên kết danh tính (`Slack/Jira/Telegram ↔ Principal`) |
| **Org Intake Portal** — Cấp phát token từ Secret Manager | **Phân phối Secret độc lập** cho token máy/seat | **Giữ tách biệt:** không gộp vào state điều phối hay quyền dispatch |
| **Org Intake Portal** — Relay `POST /reply` của Slack | Thay bằng **Slack Connector** nối thẳng vào Wolong Core | **Gỡ bỏ** sau khi hoàn tất cutover Slack Connector |
| **Legacy Ticket Bridge** — Jira webhook, Telegram poller, Slack bridge | Thay bằng các binding trong **Wolong Connector Worker** (`conn_jira_a`, `conn_jira_b`, `conn_slack_*`, `conn_tg_ops`) | **Tách & Khai tử** |
| **Legacy Ticket Bridge** — Poll routing định kỳ, overflow thủ công sang host phụ, gọi thẳng supervisor | Thay thế hoàn toàn bởi **Wolong Core** (write-through config, multi-host quota admission, một sổ sự thật) | **Xóa hẳn** |
| **Các Agent Room hiện có** (trên Cloud Workspace + Local VM) | **Harness Adapter đầu tiên** bên dưới Wolong Host Daemon | **Giữ làm runtime khởi đầu**, sau đó trộn dần driver native Claude Code / Codex / DSH |

---

## 3. Ví dụ Connection Bindings (0 Dòng Code Core)

Nối nhiều dự án (`PROJ_A` và `PROJ_B`) hoàn toàn là cấu hình runtime:

- **`conn_jira_a`**: `connectorType: "jira"`, `projectId: "proj_alpha"`, `scope.projectKeys: ["PROJ_A"]`, `role.mirrorDecisionStatus: true`.
- **`conn_jira_b`**: `connectorType: "jira"`, `projectId: "proj_beta"`, `scope.projectKeys: ["PROJ_B"]`, `role.mirrorDecisionStatus: true`.
- **`conn_slack_a`**: `connectorType: "slack"`, `projectId: "proj_alpha"`, `role.primaryDecisionChannel: true`.
- **`conn_slack_b`**: `connectorType: "slack"`, `projectId: "proj_beta"`, `role.primaryDecisionChannel: true`.
- **`conn_tg_ops`**: `connectorType: "telegram"`, `singlePollerScope: "bot_credential"` (đúng 1 poller có khóa epoch cho mỗi bot token thực, hoặc webhook mode qua ingress sẵn có), dùng cho mirror cảnh báo vận hành.

Ngày mai tổ chức mở thêm repo thứ 3 hay dự án khách hàng mới, **admin** chỉ cần đăng ký thêm `ConnectionBinding` trên Org Intake Portal — **không sửa Core, không rebuild Connector**.

---

## 4. Lộ trình Migration Không Trùng Quyền (Thay thế Bridge Cũ)

**Nguyên tắc vàng:** Tại mọi thời điểm, tuyệt đối không để cả bridge cũ lẫn Wolong cùng cầm quyền start cho cùng một Jira project key.

1. **Pha 0 — Điều kiện tiên quyết:**
   - Dựng Wolong Core (headless) + Shared Connector Worker + Break-Glass CLI (`wolong`) với định danh operator `human` độc lập.
   - Nạp bảng liên kết danh tính principal qua Org Intake Portal (có audit admin hoặc xác minh sở hữu tài khoản).
2. **Pha 1 — Chế độ Shadow:**
   - Nhân bản sự kiện Jira/GitHub vào Wolong Core ở chế độ chỉ quan sát (không start task, không ghi ngược).
   - Đối chiếu quyết định triage / blast radius dự kiến của Wolong với thực tế của bridge cũ.
3. **Pha 2 — Cô lập Connector:**
   - Bật Jira inbound và Slack Connector vào hàng đợi ingest bền của Wolong; tạm giữ cầu nối `POST /reply` trong giai đoạn chuyển giao với luật chốt một đường duy nhất.
   - Chạy pilot Telegram Connector bằng **bot token thứ hai riêng biệt** để không dính lỗi `409 Conflict` với bridge cũ.
4. **Pha 3 — Cutover từng Project (Chuyển đồng thời Cấu hình + Quyền Start, Break-Before-Make):**
   - Chuyển **`PROJ_B`** trước:
     1. Chuyển routing seat của `PROJ_B` sang Wolong Core (ghi xuyên từ Org Intake Portal); **giữ routing cũ của `PROJ_A` còn hiệu lực (hoặc đóng băng rõ ràng)** trong lúc bridge cũ vẫn giữ `PROJ_A`.
     2. Thu hồi quyền start của bridge cũ trên `PROJ_B` (chờ task đang chạy rút hết sạch), sau đó mới bật quyền start trên Wolong cho `PROJ_B`.
     3. Nghiệm thu theo bộ tiêu chí bác bỏ pilot (giảm thực tổng thời gian chú ý, 0 vi phạm thẩm quyền ngầm, chạy chaos test tắt Portal + restart Core + replay webhook).
   - Lặp lại cutover cho **`PROJ_A`**, thay hẳn nhánh overflow thủ công bằng Host Quota Cloud + Local VM của Wolong.
5. **Pha 4 — Khai tử hệ cũ:**
   - Chỉ sau khi **project cuối cùng** hoàn tất cutover: tắt vòng poll routing cũ trên toàn cục, dừng hẳn bridge cũ, gỡ relay `POST /reply` khỏi Org Intake Portal và nghỉ hưu bot Telegram cũ.
