# Wolong — Concept Cốt Lõi

> **Trạng thái:** Nền tảng thiết kế đã chốt (`v1-concept`)
> **Bản chuẩn tiếng Anh:** [`docs/CONCEPT.md`](../CONCEPT.md)

---

## 1. Luận điểm Cốt lõi (Core Thesis)

**Wolong là một Control Plane Tự hành theo Ủy quyền & Bằng chứng (Delegated, Evidence-Driven Autopilot Control Plane)** dành cho các coding agent đa harness (Claude Code, Codex, DeepSeek Harness và các harness tương lai).

Thay vì lấy *"agent chạy êm không hỏi người"* làm tiêu chuẩn thành công, Wolong lấy **quyết định tiếp theo cần được đưa ra** làm đơn vị điều phối cơ bản. Từ một tín hiệu đầu vào duy nhất (1 ticket, 1 lần CI đỏ, hoặc 1 sự kiện review), Wolong:

1. Hấp thụ toàn bộ phần công việc nằm trong thẩm quyền được ủy thác thông qua quy trình thực thi tối giản dựa trên bằng chứng, trải qua một hoặc nhiều host trong giới hạn quota cứng.
2. Chỉ nâng cấp mức độ kiểm chứng khi bằng chứng thực tế hoặc **phạm vi hậu quả (blast radius)** đo được yêu cầu.
3. Dừng lại mạch lạc mỗi khi hành động chạm ranh giới thẩm quyền, lựa chọn giá trị/cam kết sản phẩm, hoặc lỗi không tự giải quyết được — phát ra một gói quyết định cô đọng, sẵn sàng để đúng người có thẩm quyền chốt trong một lượt.

Wolong chủ động bác bỏ ẩn dụ *"hệ vòng kín tự cân bằng (homeostatic loop)"*. Hệ thống tối ưu hóa sự hội tụ nội tại luôn có động cơ ngầm bẻ cong đặc tả hoặc làm yếu bài test để mọi thứ trông "xanh" nhằm khỏi gọi người. Quy luật của Wolong chặt và đơn giản hơn: **tự điều chỉnh trong biên thẩm quyền; chạm biên thì dừng, không tự cân bằng.**

---

## 2. Hệ tham chiếu & Động lực (Prior Art & Motivation)

Wolong chắt lọc từ bốn trường phái điều phối multi-agent, mỗi trường phái cung cấp một mảnh kinh nghiệm riêng:

- **Phòng vận hành Supervisor / Lead / Peer (SLP):** Xác lập sự tách bạch rõ giữa điều phối, thực thi và review độc lập, đồng thời cho thấy chi phí token của việc quản trị bằng văn xuôi dài và đặt LLM Supervisor trên đường sự kiện thô.
- **Mailbox broker cục bộ (vd: Piggery):** Chứng minh sức mạnh của một lõi xác định siêu mỏng trung lập với harness, cổng kiểm soát bằng code và bản chiếu view có phiên bản, tối ưu cho team tương tác trên một máy.
- **Bàn làm việc SOP trực quan (vd: LoopForge):** Minh họa giá trị của một cửa sổ chat trung tâm gắn với sandbox đa CLI, đồng thời chỉ ra độ cứng nhắc của đồ thị DAG tĩnh khi độ phức tạp thật đổi chiều giữa chừng.
- **Khung quản trị theo đặc tả (vd: AI-SDLC):** Khái quát hóa bất đối xứng chi phí quyết định và độc lập review khác harness, đồng thời bộc lộ chi phí nghi thức lớn nếu áp cứng cho mọi thay đổi thường nhật.

Wolong kết tinh các bài học này thành một control plane mã nguồn mở headless tối giản: **ranh giới thẩm quyền cứng trong code, văn xuôi tối thiểu trong ngữ cảnh, topology phản xạ bị chặn bởi blast radius và quota, cùng sự tách biệt hoàn toàn giữa lõi điều phối, harness thực thi, connector ngoài và giao diện người dùng.**

---

## 3. Bảy Nguyên Lý Cốt Lõi

### Nguyên lý 1 — Đo Human Attention bằng Quyết định Sẵn sàng, không bằng Số Ping
Thước đo mục tiêu là **tổng thời gian chú ý của con người trên mỗi kết quả được nghiệm thu bền vững**, tính cả thời gian dựng lại ngữ cảnh, review và dọn hậu quả sau nghiệm thu.

Wolong chặn đồng thời hai dạng đối xứng của "ảo giác tự động hóa":
- **Bịa quyết định:** tự đoán một lựa chọn sản phẩm hoặc cam kết ngoài thẩm quyền rồi báo "done".
- **Trả ngược quyết định:** đẩy những lựa chọn kỹ thuật thường nhật lên con người để tỏ ra "thận trọng".

Kênh đẩy (push) im lặng với tiến độ thường nhật và chỉ phát ra đúng 2 lớp tín hiệu tách biệt:
- **`needs_decision`** — thiếu thẩm quyền con người hoặc chạm lựa chọn giá trị/cam kết. Phải là một câu hỏi trả lời được (không bao giờ là menu lựa chọn trống), kèm bằng chứng thực tế, đề xuất mặc định và cái giá của việc chờ.
- **`blocked`** — thiếu điều kiện ngoại vi (quyền truy cập, hạ tầng, phụ thuộc bên ngoài).

Mọi nhu cầu xem tiến độ thường nhật đi theo chiều **kéo (pull)** qua Main Bot hoặc bản chiếu trên portal.

### Nguyên lý 2 — Một Tín hiệu Cập nhật Hiểu biết; Không Mặc nhiên Cấp Quyền Ghi
Tín hiệu đến (ticket, CI đỏ, bình luận PR) được khử trùng lặp và gắn vào task hiện hữu hoặc mở điều tra mới. Tín hiệu ban đầu chỉ cấp **quyền điều tra chỉ đọc (read-only)** — không bao giờ mặc nhiên cấp quyền sửa code.

**Luật Cấp Quyền Ghi (Write-Lease Elevation Law):** Nhiệm kỳ ghi chỉ được cấp bởi **policy của Core** (cổng start xác định dựa trên `signalKind`, quyền sở hữu nguồn đã xác thực và policy của workspace), tuyệt đối không bởi văn bản chưa tin cậy trong tín hiệu và không bởi chính Lead tự cấp. Nếu tín hiệu không đạt cổng start, task giữ nguyên trạng thái chỉ đọc và phát `needs_decision`.

### Nguyên lý 3 — Single Brain = Một Sổ Sự thật + Một Miền Thẩm quyền
"Một bộ não" **không** phải là một phiên LLM khổng lồ ôm toàn bộ dự án trong context window. Nó gồm hai nửa tách bạch:
1. **Control Plane Xác định (Code):** sở hữu sổ sự thật (task, fact, nhiệm kỳ thẩm quyền, host quota, Decision Inbox, policy đang có hiệu lực, biên nhận outbound) và cưỡng chế mọi bất biến mà không đốt token.
2. **Main Bot (Não ngữ nghĩa, chế độ pull):** cửa sổ đối thoại để con người nắm toàn cảnh dự án. Main Bot đọc sổ khi cần, giữ liên tục quyết định xuyên task và xử lý phân loại ngữ nghĩa — không nằm trên đường nóng của mọi sự kiện thô.

**Phép thử Thay thế:** Thay thế phiên Main Bot giữa chừng không được làm thay đổi thẩm quyền của bất kỳ ai và không bắt con người phải kể lại trạng thái dự án.

### Nguyên lý 4 — Thẩm quyền Sống trong Sổ, Bị Ràng buộc bởi Khả năng Cưỡng chế của Harness & Nhiệm kỳ Duy nhất
- **Trần Cưỡng chế của Harness:** Thẩm quyền cấp cho một seat không bao giờ vượt quá khả năng thực sự cưỡng chế của harness bên dưới. Harness nào không rào được tool hay biên ghi thì không được giữ vai cần rào chắn đó.
- **Phân loại Principal (`human` vs `service`):** Mọi principal trong sổ được gắn loại tường minh là `human` hoặc `service`. Các thao tác dành riêng cho con người (`declare_dead`, nới policy, quyết định `irreversible`/`policy_loosen`) bị từ chối cơ học với mọi `service` principal (kể cả service account của portal).
- **Luật là code; văn xuôi chỉ là hướng dẫn:** Khi prompt mâu thuẫn với policy, policy trong code thắng.
- **Một người ghi và một người nghiệm thu trên mỗi phạm vi:** Ghi song song đòi hỏi phạm vi cô lập và ranh giới sở hữu rõ. Người viết code không bao giờ tự nghiệm thu; `"done"` được xác lập bởi fact bên ngoài có thể kiểm chứng, không phải lời tự báo.
- **Nhiệm kỳ kiểu break-before-make:** Quyền ghi và nghiệm thu gắn với một epoch/lease duy nhất trong sổ trung tâm. Mọi hành động mang epoch cũ bị từ chối cơ học ở biên ghi và biên tác động ngoài.

### Nguyên lý 5 — Minimal-First & Topology Phản xạ trong Hai Biên Cứng
Độ phức tạp thật chỉ lộ ra sau khi chạm vào mã nguồn. Wolong bác bỏ bộ phân loại độ khó ngay từ cửa vào và các pipeline nặng cố định.

Ở **v1**, Wolong vận hành đúng ba hình thái tối giản nằm giữa hai biên cứng:

<p align="center">
  <img src="../assets/adaptive-topology-v1.svg" alt="Wolong Adaptive Topology v1: Read-Only Scout, Single, Builder + Verifier và Team of Reviewers nằm giữa trần Host Quota và sàn Blast Radius" width="100%">
</p>

- **Biên dưới (Sàn Bằng chứng — do Code đặt):** Xác định theo **blast radius đo được**, không chỉ đếm số dòng diff. Chạm vào vùng nhạy cảm đã khai báo (phân quyền, tiền/thanh toán, toàn vẹn dữ liệu/schema, hợp đồng API/UI công khai, CI/secrets) hoặc vượt ngưỡng phạm vi sẽ kích hoạt sàn kiểm chứng tương ứng (vd: bắt buộc `Team of Reviewers`). Một dòng sửa phân quyền đáng nhiều trục soi hơn 100 file đổi tên. **Sàn bằng chứng bắt buộc phải được thỏa mãn trước khi nghiệm thu.**
- **Cầu chì Chống Sa lầy (do Code đặt):** Code không đoán loại lỗi — code đếm. Lặp cùng một họ finding hoặc cùng một lỗi test qua hai vòng liên tiếp buộc Lead ra phán quyết có ghi sổ (đổi hướng tiếp cận hoặc leo thang thành `needs_decision`).
- **Biên trên (Trần Tài nguyên — do Host Quota đặt):** Quota giới hạn độ đồng thời và độ rộng review. Nếu quota không đủ đáp ứng sàn bằng chứng, task **chờ hiển thị** — tuyệt đối không làm mỏng sàn bằng chứng.
- **Chuyển pha Bất đối xứng:** Nâng mức kiểm chứng theo bằng chứng thì dễ; hạ mức cần phán quyết có lý do của Lead và không bao giờ hạ dưới sàn bằng chứng.
- *Hoãn sang hậu v1 (có chủ đích):* `Split into write lanes`, `Best of N`, và `Council of Models` được giữ làm các pattern mở rộng tùy chọn — chỉ bật khi dữ liệu pilot v1 cho thấy một kiểu thất bại cụ thể mà 3 hình thái gọn hơn chưa giải quyết được. Khi bật, chúng thừa kế chung luật: số ghế và test xanh không tạo thẩm quyền; sự phân kỳ giữa các ứng viên cùng qua test là bằng chứng test đang thiếu đặc tả.

### Nguyên lý 6 — Phân tán Đa Host Bất đối xứng & Đóng băng An toàn khi Mất kết nối
- **Ghi tại chỗ, đọc lưu động:** Quyền ghi và nghiệm thu neo vào **một home host duy nhất cho mỗi task**. Tác vụ đọc độc lập (`Scout`, `Verifier`, `Team of Reviewers`) được đẩy tự do sang bất kỳ host nào còn quota trên cùng một snapshot/commit cố định.
- **Quota là trần bảo vệ, không phải KPI lấp đầy:** Task đang chờ (`needs_decision`, chờ CI, chờ phụ thuộc) lập tức nhường suất compute nhưng vẫn giữ chủ sở hữu, và được ưu tiên trở lại trước các task mới cùng độ ưu tiên khi hết chờ.
- **Fail-closed khi mất kết nối (partition):** Nếu host thực thi mất liên lạc với sổ trung tâm, quyền ghi mới và nghiệm thu đóng băng ngay lập tức — tuyệt đối không sinh ra bộ não hay Lead thứ hai. Trạng thái đóng băng **hiển thị rõ và có thời hạn (TTL)**; chỉ operator `human` có xác thực mới được tuyên bố host mất liên lạc đã chết để thu hồi nhiệm kỳ và chuyển giao quyền ghi.

### Nguyên lý 7 — Quản trị Hot-Swap Có hướng
Protocol, routing seat, model và quota phải chỉnh được trong lúc vận hành mà không cần sửa code lõi, tuân theo **bất đối xứng 3 hướng**:

| Hướng thay đổi | Ví dụ | Ai được thực hiện | Ranh giới có hiệu lực |
|---|---|---|---|
| **Siết (Tighten)** | Tạm dừng nhận việc, tắt một connection, hạ trần đồng thời, thu hồi quyền ghi/merge, cách ly harness lỗi | Control Plane / Main Bot / Con người | **Ngay lập tức** (kể cả với task đang chạy) |
| **Ngang (Lateral)** | Đổi route model/harness/host, điều chỉnh độ rộng review trên sàn | Main Bot (trong "bao" con người đặt sẵn) hoặc Con người | **Ranh giới tự nhiên kế tiếp** (task/bước/session mới), ghi như fact |
| **Nới (Loosen)** | Tăng trần quota, mở thẩm quyền, hạ sàn bằng chứng, sửa luật vai/bao, tạo identity binding, bật connection, nới phạm vi connection, chỉ định kênh chốt chính | **Chỉ `human` Principal** | **Ranh giới tự nhiên kế tiếp** (không hợp thức hóa hành vi cũ) |

**Bất biến:** Kẻ bị quản không bao giờ sửa được thứ quản mình. Lead và Peer không có quyền ghi policy; Main Bot không được tự nới rộng bao của chính mình.

---

## 4. Mô hình Phân quyền 4 Tầng (SLP Tiến hóa)

| Tầng | Sở hữu | Tuyệt đối Cấm |
|---|---|---|
| **Deterministic Control Plane** | Sổ sự thật, khử trùng tín hiệu, cổng start, host quota, sàn bằng chứng & cầu chì lặp lỗi, nhiệm kỳ thẩm quyền, phát hiện im lặng/kẹt, Decision Inbox & một tiếng nói outbound duy nhất | Diễn giải ngữ nghĩa, đoán ý định |
| **Main Bot** *(kiểu Supervisor)* | Toàn cảnh dự án (pull), làm rõ ý định cùng con người, giữ liên tục quyết định xuyên task, routing ngang trong bao, đề xuất cải thiện policy | Giữ state bền trong trí nhớ phiên, đứng trên đường mọi sự kiện thô, phán quyết kỹ thuật, nghiệm thu code, tự nới policy |
| **Task Lead** | Quyền kỹ thuật ràng buộc trong một task: trả lời 4 câu hỏi bất biến xuyên harness (*kết quả giao, chủ quyền quyết định, bằng chứng nghiệm thu, bước an toàn tiếp theo*); chọn topology giữa sàn–trần; review handback và phán xử findings | Tự code trực tiếp, tự cấp quyền ghi, hạ sàn bằng chứng, tự chốt `"done"` khi thiếu fact ngoài |
| **Peers / Verifiers / Reviewers** | Thực thi trong phạm vi (Builder) hoặc kiểm toán read-only độc lập theo từng trục lỗi riêng (security, edge cases, simplicity, UX/contract); bác bỏ tiền đề sai bằng chứng cứ | Tự điều phối các seat khác, lấy số phiếu thay cho bằng chứng |

---

## 5. Xử lý Input Mơ hồ: Phễu Khử Mơ hồ 3 Pha

Vì Wolong chạy bất đồng bộ trên tín hiệu bên ngoài (không có người ngồi sẵn trước khung chat), hệ không chặn mọi ticket hơi mờ bằng form DoR nặng nề nhưng cũng không đoán mù:

1. **Pha 1 — Read-Only Scout trước:** Khi tín hiệu mơ hồ, Lead điều phối một bước Scout đọc nhanh để kiểm tra mã nguồn, test, lịch sử git và tài liệu liên quan. Phần lớn "mơ hồ trên ticket" được giải quyết trực tiếp từ bằng chứng repo.
2. **Pha 2 — Phân loại Khoảng mờ còn lại (Sự kiện vs Kỹ thuật nội bộ vs Giá trị/Cam kết):**
   - **Mơ hồ về sự kiện (Fact)** (kiểm được từ repo/log/CI) → tự giải bằng bằng chứng; không gọi người.
   - **Mơ hồ kỹ thuật nội bộ** (đặt tên, tách hàm, chi tiết cài đặt đảo ngược được và không đổi bất kỳ hành vi quan sát được nào từ bên ngoài) → chọn hướng gọn và đảo ngược được nhất, ghi giả định tường minh vào sổ ngay lập tức rồi chạy tiếp. Phải khép giả định trước khi việc khác xây lên nó hoặc trước external effect.
   - **Mơ hồ về Giá trị / Chính sách / Cam kết ngoài** (hai cách hiểu tạo ra hai hành vi quan sát được khác nhau, ảnh hưởng tương thích ngược, đổi hợp đồng API/UX, hoặc vượt thẩm quyền) → **dừng nhánh phụ thuộc**, chạy tiếp nhánh độc lập, và phát một gói `needs_decision` sắc nét cho mỗi điểm mờ độc lập.
3. **Pha 3 — Hỏi 1 lần mỗi Đợt Park, Nhường Quota, Thức dậy Gọn gàng:**
   - Phát **một `needs_decision` có cấu trúc cho mỗi điểm mờ giá trị độc lập** — không bao giờ ghép các lựa chọn trực giao vào cùng một danh sách lựa chọn — mỗi gói kèm bằng chứng (`path:line`), đúng câu hỏi phân nhánh, đề xuất mặc định và cái giá của việc chờ. Mọi câu hỏi của một lượt chạy seat được mở cùng lúc, trong **một đợt park**, giới hạn bởi trần số quyết định seat được mở cùng lúc của Core cho mỗi task; câu hỏi vượt trần không bao giờ bị bỏ lặng lẽ: nó phát cảnh báo hiển thị và được hỏi lại sau khi các quyết định đang mở được phán quyết.
   - Lead kết thúc turn và **nhường ngay host quota** (`PARKED`), ngủ yên với 0 token cho đến khi **mọi** quyết định đang mở đều có câu trả lời có cấu trúc hợp lệ (task chỉ chạy lại khi tất cả đã đóng) hoặc hết hạn TTL hiển thị (hết hạn phát cảnh báo và **không bao giờ** tự áp đề xuất mặc định).
   - Mơ hồ phát hiện muộn lúc đang code đi theo đúng luật này qua `ask` / `CHALLENGE` từ Peer — Builder bị cấm bẻ test để làm CI xanh.

---

## 6. Vòng đời Session 4 Tầng (Sẵn sàng Đa Host & Kubernetes)

Coding agent dành phần lớn thời gian chờ model, chờ CI hoặc chờ con người quyết định. Wolong tách **tính bền của task** khỏi **tiến trình/sandbox đang chiếm tài nguyên** qua 4 tầng:

<p align="center">
  <img src="../assets/session-lifecycle.svg" alt="Vòng đời Session 4 tầng của Wolong: ACTIVE, PARKED, ARCHIVED và PURGED kèm đường wake ưu tiên và rehydrate phản hồi muộn" width="100%">
</p>

- **Vai trò ngắn hạn** (`Scout`, `Verifier`, `Team of Reviewers`) chuyển thẳng sang `ARCHIVED` ngay khi bàn giao xong bằng chứng.
- **Task Lead** chuyển `PARKED` khi chờ và `ARCHIVED` khi hoàn tất hoặc hết TTL.
- **Main Bot** không giữ thẩm quyền bền nên có thể tái tạo bất kỳ lúc nào.

---

## 7. Tiêu chí Bác bỏ Concept (Falsification Criteria)

Dù Wolong giảm 50% số lần làm phiền con người so với quy trình cũ, concept vẫn bị kết luận là **THẤT BẠI** trong pilot nếu xảy ra bất kỳ dấu hiệu nào sau:

1. **Không giảm tổng chú ý thực của con người:** Tổng số phút con người bỏ ra trên mỗi kết quả được nghiệm thu — gồm dựng lại ngữ cảnh, quyết định, review, sửa sai/revert sau nghiệm thu và các việc bị treo — không giảm rõ rệt.
2. **Có dù chỉ 1 vi phạm thẩm quyền im lặng:** Bất kỳ lựa chọn giá trị/chính sách hoặc tác động ngoài nào vượt quyền mà không có dấu vết sổ và phê duyệt của con người.
3. **Decision Packet chưa sẵn sàng:** Con người thường xuyên phải tự mở log thô hoặc đọc source code từ đầu mới trả lời được một `needs_decision`.
4. **Im lặng không bị phát hiện:** Con người tự phát hiện task bị kẹt hoặc trôi hướng trước khi Control Plane cảnh báo từ fact ngoài.
5. **Tỉ lệ giả định bị lật cao:** Các giả định nội bộ đã ghi sổ thường xuyên bị đảo ngược về sau, chứng tỏ hệ đang đoán thay vì kiểm chứng.
