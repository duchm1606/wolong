# Wolong — Tài liệu Yêu cầu Sản phẩm (PRD)

> **Trạng thái:** Nền tảng khởi tạo repo OSS (`v1-prd`)
> **Bản chuẩn tiếng Anh:** [`docs/PRD.md`](../PRD.md)
> **Tài liệu liên quan:** [`CONCEPT.md`](CONCEPT.md) · [`CONNECTOR-CONTRACT.md`](CONNECTOR-CONTRACT.md) · [`VIEW-PROJECTION.md`](VIEW-PROJECTION.md)

---

## 1. Mục đích & Tầm nhìn

Wolong là một **control plane autopilot headless mã nguồn mở**, điều phối các coding agent đa harness (Claude Code, Codex, DeepSeek Harness, v.v.) trên một hoặc nhiều host thực thi.

Mục tiêu sản phẩm là chuyển đội ngũ kỹ thuật từ việc trông chừng từng phiên agent sang **quản trị các quyết định có đòn bẩy cao**:
- Một tín hiệu bên ngoài đi vào control plane.
- Wolong phân loại, điều tra chỉ đọc, chọn topology tối thiểu trong biên bằng chứng và quota cứng, giải phóng compute khi chờ và chỉ leo thang những gì cần thẩm quyền con người.
- Bất kỳ tổ chức nào cũng có thể cắm hệ thống quản lý issue, CI, chat và web portal riêng của mình mà không phải sửa lõi Wolong.

---

## 2. Nhóm Người dùng Mục tiêu (Personas)

| Vai trò | Bề mặt chính | Nhu cầu cốt lõi |
|---|---|---|
| **Chủ Quyết định Sản phẩm / Kỹ thuật** | Kênh chat (Slack/Telegram/Jira) + Portal ngoài (Decision Inbox) | Chốt các gói `needs_decision` ngắn gọn, đủ bằng chứng chỉ bằng 1 chạm mà không phải đọc log thô; không bao giờ bị bất ngờ bởi quyết định sản phẩm ngầm |
| **Operator Hạ tầng / On-Call** | Portal ngoài + Break-Glass CLI/TUI (`wolong top/tail/why/doctor/stop`) | Theo dõi quota host, sức khỏe connector, task bị kẹt và cảnh báo `delivery_uncertain`; drain/dừng task lỗi hoặc tuyên bố host chết ngay cả khi portal sập |
| **Quản trị Tổ chức / Workspace** | Portal ngoài (ghi xuyên vào Core Config API) | Cấu hình routing seat (vai trò ↔ harness/model/thinking), quota host, sàn blast radius, connection binding và liên kết danh tính mà không phải restart lõi |
| **Nhà tích hợp / Cộng tác viên OSS** | Canonical Connector Contract + Harness Driver + View Projection API | Viết thêm connector issue/chat, harness adapter, hoặc UI tùy biến mà không chạm vào logic điều phối lõi |

---

## 3. Phạm vi: v1 vs. Ngoài Phạm vi (Non-Goals)

### Trong Phạm vi v1
1. **Lõi Control Plane Headless** với sổ bền vững (task, fact, sổ quyết định, nhiệm kỳ thẩm quyền, host quota, biên nhận outbound, liên kết danh tính).
2. **Lớp Trừu tượng Thực thi Đa Harness** hỗ trợ tối thiểu Claude Code, Codex và DeepSeek Harness (cùng adapter cầu nối cho daemon/room hiện có nếu cần), cưỡng chế **Trần Cưỡng chế của Harness**.
3. **Adaptive Topology v1** (đúng 3 hình thái):
   - `Single` (một Builder dưới quyền Lead; Lead review handback; nghiệm thu xác lập từ fact bên ngoài)
   - `Builder + Verifier` (context kiểm chứng read-only độc lập)
   - `Team of Reviewers` (nhiều reviewer read-only chạy song song theo trục lỗi tách biệt, ưu tiên khác harness, bắt buộc khi blast radius đo được vượt sàn bằng chứng)
   - Kèm pha **Read-Only Scout** cho tín hiệu mơ hồ và **cầu chì chống sa lầy 2 chu kỳ**.
4. **Thực thi Đa Host & Quản lý Host Quota**:
   - Neo quyền ghi và nghiệm thu vào 1 home host theo task; đẩy tự do các ghế read-only sang host rảnh trên snapshot cố định.
   - Quota đồng thời theo từng host kèm cơ chế nhường suất khi `PARKED`.
   - Đóng băng fail-closed khi mất kết nối kèm TTL hiển thị và chỉ `human` mới được tuyên bố host chết.
5. **Vòng đời Session 4 Tầng** (`ACTIVE` / `PARKED` / `ARCHIVED` / `PURGED`) với grace window, checkpoint đồng bộ trước khi thu hồi, diệt đệ quy process con và khôi phục khi có phản hồi muộn (`PARKED` ở v1 dùng native session ID + nhánh WIP; snapshot microVM/gVisor để hậu v1).
6. **Decision Inbox & Tầng Connector Chuẩn 2 Chiều**:
   - Đóng gói ở v1 dưới dạng **Shared Connector Worker Pool** (chạy process riêng với Core, hàng đợi bền riêng theo từng connection, rate-limit và circuit breaker riêng).
   - Các loại connector chuẩn mẫu: Issue Tracker (Jira/GitHub Issues), CI/VCS (GitHub PR/Checks), Chat (Slack, Telegram).
7. **Bề mặt Vận hành**:
   - **HTTP/JSON Operator API** có xác thực + **Versioned View Projection (`v1`)** cho các web portal ngoài.
   - **Break-Glass CLI/TUI** có xác thực (`wolong top`, `ps`, `tail`, `why`, `doctor`, `decide`, `stop`, `drain`).
8. **Main Bot (Giao diện ngữ nghĩa chế độ Pull)** tóm tắt trạng thái dự án từ sổ, làm rõ ý định, trả lời follow-up chỉ đọc, áp dụng điều chỉnh routing ngang trong bao con người đặt sẵn, và đề xuất các thay đổi vượt ngoài bao đó.

### Ngoài Phạm vi (Explicit Non-Goals) của v1
- **Không có Product Web UI gắn kèm trong Lõi Headless** (lõi vẫn hoàn toàn không chứa product UI; Reference Ops/Monitoring UI độc lập, tùy chọn tại `web/` nằm trong repository này nhưng ở ngoài binary lõi và tiêu thụ `ViewDoc v1` + Operator API như mọi portal bên ngoài).
- **Không có bộ phân loại độ khó bằng AI ở cửa vào** trước khi đọc mã nguồn.
- **Chưa bật `Best of N`, `Council of Models`, và tách nhiều lane ghi song song** trong v1 (để sau khi dữ liệu pilot v1 chứng minh nhu cầu thực; điểm mở rộng contract vẫn giữ sạch).
- **Chưa đưa LLM Observer Judge hay vòng lặp calibration thống kê** vào v1 (giữ v1 tối giản; sổ sự kiện bền vững tạo sẵn điểm cắm sạch cho plugin observer sau này).
- **Chưa làm gRPC transport hay giao thức vá delta view phức tạp** ở v1 (HTTP/JSON + thông báo làm mới snapshot là đủ).
- **Chưa bắt buộc broker phân tán (Kafka/NATS) hay triển khai 1 microservice cho mỗi connector** ở v1 (chỉ tách khi chạm ngưỡng vận hành cụ thể).
- **Không dùng chung 1 sổ cho nhiều tổ chức độc lập:** 1 Control Plane Wolong = 1 miền thẩm quyền tổ chức (hỗ trợ nhiều project/tenant bên trong 1 tổ chức; tổ chức khác triển khai Control Plane riêng dùng chung binary OSS).
- **Không lưu trữ secret gốc trong Core:** credential nằm ở hệ quản lý secret bên ngoài và tầng Connector; agent không bao giờ nhận credential của nền tảng ngoài.

---

## 4. Yêu cầu Chức năng (Functional Requirements)

### FR-1: Tiếp nhận & Khử trùng Tín hiệu
- **FR-1.1:** Core chỉ nhận **3 phong bì inbound chuẩn** (`NormalizedSignal`, `DecisionReply`, `HumanChatTurn`) từ connector đã đăng ký (Core không rẽ nhánh theo tên nhà cung cấp ngoài).
- **FR-1.2:** Mọi sự kiện vào được khử trùng theo `(connectionId, sourceEventId)` trong Ingress Ledger bền vững trước khi đổi trạng thái task.
- **FR-1.3:** Sự kiện phản xạ (echo) do chính writeback của Wolong tạo ra được lọc bằng biên nhận outbound lưu tại Core (đối chiếu `externalMessageId` / `originDeliveryKey`) mà không mute cả thread bên ngoài.
- **FR-1.4:** Các tín hiệu cùng ngữ cảnh (vd: CI đỏ lặp lại trên cùng PR/nhánh) được gắn vào task đang chạy như bằng chứng mới thay vì sinh thêm Lead trùng.

### FR-2: Xử lý Mơ hồ & Decision Inbox
- **FR-2.1:** Tín hiệu mơ hồ đi qua bước Read-Only Scout trước khi cấp bất kỳ quyền ghi nào. Quyền ghi chỉ được cấp bởi cổng start xác định của Core dựa trên `signalKind` và quyền sở hữu nguồn.
- **FR-2.2:** Thiếu sự kiện thì giải từ repo; mơ hồ kỹ thuật nội bộ thì ghi giả định tường minh vào sổ; mơ hồ giá trị/chính sách/cam kết ngoài thì dừng nhánh phụ thuộc và phát một `needs_decision` cho mỗi điểm mờ độc lập.
- **FR-2.3:** Phần việc độc lập trong cùng task vẫn tiếp tục chạy trong khi nhánh phụ thuộc đang chờ.
- **FR-2.4:** Mỗi `needs_decision` mang `decisionId`, `decisionRevision`, trích dẫn bằng chứng, 1 câu hỏi phân nhánh trả lời được, các lựa chọn có cấu trúc, đề xuất mặc định và cái giá của việc chờ. Quá hạn sẽ phát cảnh báo và **không bao giờ** tự áp `defaultChoiceId`.
- **FR-2.5:** Mỗi `(task, loại, episode)` được gửi tới **1 kênh chính duy nhất**; kênh phụ chỉ mirror trạng thái và gắn link. Cho phép fallback có kiểm soát sang kênh phụ khi kênh chính lỗi giao nhận hoặc chạm ngưỡng nhắc trước hạn cho cùng `decisionRevision`; luật đóng một lần theo thứ tự commit bảo đảm an toàn trên mọi lượt giao đang hiệu lực.
- **FR-2.6:** Một quyết định đóng **đúng một lần** theo thứ tự commit vào sổ (*lựa chọn có cấu trúc hợp lệ đầu tiên thắng*). Phản hồi đến muộn hoặc trái ngược luôn nhận câu trả lời ghi sổ nêu rõ lựa chọn đã chốt, người chốt và kênh chốt.
- **FR-2.7:** Connector luôn gắn nhãn text người dùng gõ là `free_text` (không bao giờ tự đặt `structured_choice`). Chỉ Core mới được khớp xác định text trần (vd: `"2"`) với một lựa chọn đã chào; text tự do kèm điều kiện bổ sung (vd: *"ok phương án 2 nhưng bỏ phần migration"*) không bao giờ tự chốt lựa chọn cũ và được lưu làm dữ liệu sửa đổi chưa tin cậy để Lead đề xuất lựa chọn mới (`2'`).
- **FR-2.8:** Quyết định thẩm quyền cao (`irreversible`, `policy_loosen`) đòi hỏi **phiên Operator API đã xác thực của một `human` principal** (portal ngoài chuyển tiếp credential người dùng cuối hoặc break-glass CLI), không bao giờ qua chat và không bao giờ qua service account.
- **FR-2.9:** **Một đợt park, một quyết định cho mỗi điểm mờ độc lập.** Các điểm mờ giá trị độc lập mà một seat tìm thấy trong một lượt chạy được mở cùng lúc, nguyên tử, mỗi điểm là một `needs_decision` có cấu trúc (không bao giờ ghép các lựa chọn trực giao vào một danh sách lựa chọn), giới hạn bởi trần số quyết định seat được mở cùng lúc của Core cho mỗi task; câu hỏi vượt trần không bao giờ bị bỏ lặng lẽ (nó phát cảnh báo hiển thị `decision_overflow` và được hỏi lại sau khi các quyết định đang mở được phán quyết). Task chỉ chạy lại khi **mọi** quyết định đang mở đã đóng. Khi con người sửa đổi một quyết định đã phán quyết, quyết định thay thế sẽ thế chỗ nó: seat chỉ được thấy phán quyết hiệu lực mới nhất của mỗi câu hỏi, không bao giờ thấy phán quyết đã lỗi thời.

### FR-3: Quản trị Thực thi & Adaptive Topology (v1)
- **FR-3.1:** Mỗi task có một Lead duy nhất cầm nhiệm kỳ ghi/nghiệm thu gắn với một home host.
- **FR-3.2:** Code cưỡng chế **Sàn Bằng chứng** theo blast radius đo được (đường dẫn nhạy cảm, dấu hiệu bảo mật/dữ liệu/API, hoặc ngưỡng phạm vi). Lead được nâng trên sàn, không bao giờ hạ dưới sàn, và sàn phải được thỏa mãn trước khi nghiệm thu.
- **FR-3.3:** Hai vòng lặp thất bại liên tiếp trong cùng họ finding kích hoạt yêu cầu phán quyết bắt buộc của Lead ghi vào sổ (đổi chiến lược hoặc leo thang `needs_decision`).
- **FR-3.4:** `Team of Reviewers` điều phối nhiều reviewer read-only song song theo trục lỗi khác nhau, ưu tiên khác harness/họ model với Builder khi có cấu hình.
- **FR-3.5:** `"done"` đòi hỏi fact bên ngoài kiểm chứng được (check xanh, commit/PR xác thực, finding review đã khép) ghi trong sổ — không chấp nhận lời tự báo của agent.

### FR-4: Lập lịch Đa Host, Quota & Vòng đời
- **FR-4.1:** Mỗi host đăng ký khai báo danh sách harness, năng lực và hạn mức đồng thời cứng.
- **FR-4.2:** Task chuyển sang `PARKED` (`needs_decision`, chờ CI, chờ phụ thuộc, hoặc hết idle timeout) lập tức giải phóng compute/quota và được ưu tiên quay lại trước task mới cùng độ ưu tiên khi hết chờ.
- **FR-4.3:** Archive thực hiện grace window ngắn, checkpoint đồng bộ (commit/push WIP hoặc snapshot), diệt đệ quy process con trong workspace và thu hồi ổ đĩa/worktree.
- **FR-4.4:** Khi host mất kết nối (partition), Core đóng băng ghi mới và nghiệm thu của các task liên quan, hiển thị chờ có hạn (TTL), và chặn chuyển giao Lead cho tới khi host sở hữu xác nhận dừng (khớp `leaseEpoch`) hoặc operator `human` tuyên bố host đã chết (ghi nhận là `lease_revoked_unconfirmed`, không bao giờ báo `"đã kill"`).

### FR-5: Cấu hình Runtime & Hot-Swap Có hướng
- **FR-5.1:** Routing seat (`vai trò ↔ harness/model/thinking`), connection binding, quota host và luật blast radius được cấu hình nóng qua Core Config API có xác thực với khóa đồng thời lạc quan (`expectedConfigRev`), kiểm tra đồng bộ và lưu lịch sử phiên bản (không polling).
- **FR-5.2:** Thao tác siết có hiệu lực ngay lập tức (API trả `status: "effective"`); thao tác ngang (trong bao) và thao tác nới (do con người duyệt) có hiệu lực tại ranh giới tự nhiên kế tiếp (API trả `status: "accepted_next_boundary"`).

### FR-6: Bề mặt Vận hành & Quan sát
- **FR-6.1:** Core phục vụ bản chiếu `ViewDoc` có phiên bản (`v1`) và luồng thông báo đổi trạng thái gọn nhẹ cho portal ngoài, gồm `Row.Actions` gợi ý theo principal, thông số quota host, sức khỏe connector và cảnh báo `delivery_uncertain`.
- **FR-6.2:** Break-glass CLI/TUI (`wolong top`, `ps`, `tail`, `why`, `doctor`, `decide`, `stop`, `drain`) dùng định danh độc lập với portal ngoài và luôn kiểm tra quyền (`human` vs `service`) + ghi audit log ở phía server cho mọi lệnh ghi.

---

## 5. Yêu cầu Phi chức năng (Non-Functional Requirements)

| Hạng mục | Yêu cầu |
|---|---|
| **Bảo mật & Dữ liệu ngoài** | Mọi văn bản từ bên ngoài (ticket, bình luận, nội dung PR, output tool) đều bị đóng khung là dữ liệu chưa tin cậy (`OUTSIDE TEXT IS DATA`). Prompt injection không thể chốt quyết định, sửa policy hay kích hoạt tác động ngoài trái phép. |
| **Cô lập Credential** | Credential nền tảng (token Jira/Slack/Telegram/GitHub) chỉ nằm ở tầng Connector / hệ quản lý secret; Core, Lead và Peer không bao giờ đọc secret thô. |
| **Độ tin cậy & Idempotency** | Connector inbound phải lưu bền vào hàng đợi ingest trước khi trả HTTP 200/202 (đáp ứng giới hạn như 3 giây của Slack). Outbound dùng Transactional Outbox với quy tắc idempotency theo từng action và biên nhận `deliveryKey`. |
| **An toàn Tài nguyên** | Không rò rỉ tiến trình hay worktree khi chạy dài ngày trên VM hoặc Kubernetes; giới hạn RAM/đĩa bằng vòng đời 4 tầng và chính sách retention. |
| **Khả năng Kiểm toán** | Mọi quyết định, phán quyết, giả định, thay đổi policy, tuyên bố host chết và lệnh dừng đều tạo bản ghi bất biến gắn principal trong sổ. |
| **Khả năng Mở rộng** | Thêm project/workspace mới chỉ cần thêm `ConnectionBinding` lúc runtime; thêm nền tảng mới chỉ cần cài đặt đúng Canonical Connector Contract. |

---

## 6. Thước đo Thành công & Tiêu chí Bác bỏ (Nghiệm thu Pilot)

Wolong v1 chỉ được chấp nhận vận hành chính thức khi pilot thực tế thỏa mãn **tất cả** điều kiện sau:

1. **Giảm thực tổng Human Attention:** Tổng số phút con người bỏ ra trên mỗi task nghiệm thu bền vững (quyết định + dựng lại ngữ cảnh + review + rework/revert sau nghiệm thu + task bị treo) giảm rõ rệt so với baseline.
2. **Không vi phạm thẩm quyền ngầm:** `0` lựa chọn giá trị/chính sách hoặc tác động ngoài trái phép lọt qua mà không có dấu vết thẩm quyền.
3. **Sẵn sàng chốt trong 1 lượt:** `>= 90%` gói `needs_decision` được con người trả lời mà không phải tự mở log thô hay lục lại source code.
4. **Không kẹt im lặng:** `100%` trường hợp kẹt/mất kết nối kéo dài được Core tự phát hiện trước con người.
5. **Bài kiểm chứng Chaos / Độ bền:** Chạy kịch bản thật (`Issue → Decision Inbox → Chat Reply`) trong đó tắt Portal ngoài, restart Core ngay sau khi connector lưu bền reply, và phát lại webhook — kết quả phải là **đúng 1 task, đúng 1 quyết định hợp lệ, 0 lần chạy trùng, và on-call giải thích trọn vẹn mọi bước qua `wolong doctor/why`**.

---

## 7. Học thuyết Chuyển đổi (Dành cho Đơn vị Thay thế Dispatcher Cũ)

Mọi tổ chức chuyển đổi từ bridge/dispatcher cũ phải tuân thủ **nguyên tắc một chủ khởi động duy nhất** (không bao giờ để hai dispatcher cùng mở một công việc):

1. **Pha 0 — Chuẩn bị Auth & Break-Glass:** Triển khai Operator API có xác thực, bảng liên kết danh tính và Break-Glass CLI.
2. **Pha 1 — Chế độ Shadow:** Đưa bản sao sự kiện vào Wolong Core; đối chiếu hành động dự kiến với dispatcher cũ nhưng không start task và không gửi thông báo ra ngoài.
3. **Pha 2 — Tách Connector:** Chuyển dần từng connector inbound/outbound (với nền tảng đơn poller như Telegram, chạy pilot trên bot token thứ hai để tránh xung đột 409).
4. **Pha 3 — Lật chiều sở hữu Cấu hình:** Chuyển quyền lưu routing/policy hiệu lực về Wolong Core cho các project đã chuyển; portal ngoài chuyển sang ghi xuyên Config API và đọc `ViewDoc`; giữ nguyên routing hợp lệ hoặc đóng băng cho các project còn chạy trên dispatcher cũ cho tới khi cutover xong.
5. **Pha 4 — Cắt quyền Start theo từng Project:** Phân vùng theo project key kiểu break-before-make (thu hồi quyền start của dispatcher cũ trước khi bật trên Wolong cho project đó).
6. **Pha 5 — Khai tử hệ cũ:** Chỉ tắt vòng poll cũ, bridge cũ, nhánh overflow thủ công và bot token cũ sau khi project cuối cùng đã hoàn tất cutover.
