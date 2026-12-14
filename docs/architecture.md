# Cấu trúc khởi động & phân tầng backend

`cmd/api/main.go` → `internal/app.Run(ctx)` là điểm ghép ứng dụng. Entrypoint nhận
signal và báo lỗi sau khi cleanup hoàn tất; không truy vấn dữ liệu hay đăng
ký từng endpoint ở đây.

| Vị trí | Trách nhiệm |
| --- | --- |
| `cmd/api/`, `cmd/dev/`, `cmd/teststudio/` | Các entrypoint độc lập: API server chính, trình khởi chạy Redis + API local, và giao diện Test Studio độc lập |
| `internal/app/` | Nạp `.env` tùy chọn, kiểm tra cấu hình/trusted proxies, mở/đóng kho dữ liệu, cài đặt global rate limits, khởi động HTTP server và workers |
| `internal/apperrors/` | Bảng ánh xạ mã lỗi domain tập trung cho cả HTTP và WebSocket (kèm nhóm tương thích legacy `legacy.go`) |
| `internal/platform/` | Hạ tầng kỹ thuật & adapter bên ngoài: `database` (MySQL/Mongo/Redis), `realtime` (WebSocket hub & local flood gate), `ratelimit` (Redis Lua token bucket), `shipping` (GHN quote-only client), `livekit` (JWT & Twirp RoomService), `auth` (JWT), `mailer` (Brevo), `media` (upload ảnh) |
| `internal/models/` & `internal/models/legacy/` | Các GORM/BSON entities thuần túy; các model/struct chưa kích hoạt (`Wallet`, `Transaction`, `RegisterInput`) được tách gọn trong nhóm legacy |
| `internal/migrations/` | Toàn bộ migration SQL (`MigrateAll`, `livestream_products.product_id`) và migration lịch sử comment từ SQL sang MongoDB khi khởi động |
| `internal/services/` | Nghiệp vụ tách rõ theo domain: `common`, `users`, `products`, `orders`, `livestreams`, `shipping`, `chat` |
| `internal/workers/` | Các tiến trình chạy nền dài hạn: `direct_chat_worker.go` (Redis Stream → MongoDB) và `livestream_lifecycle.go` (đối soát publisher LiveKit) |
| `internal/transport/http/` | `middleware/` (`auth`, `body_limit`, `rate_limit`, `legacy`), `handlers/` (tách theo domain), `routes/` (nhóm endpoint & bộ integration test theo domain) |
| `internal/transport/ws/` | Adapter WebSocket đăng ký các lệnh `lives`, `orders`, `comments`, `shipping`, `chat` và giới hạn tốc độ theo frame |
| `testing/postman/`, `testing/teststudio/` | Bộ Postman gốc (Single Source of Truth) và giao diện Test Studio nhúng (`npm run sync` đồng bộ dữ liệu sang `dist/data/`) |
| `docs/`, `scripts/`, `archive/` | Tài liệu kỹ thuật tập trung, script tiện ích dev, và kho lưu trữ log/bản nén lịch sử |

`database.DB`, `database.ChatCollection` và `database.RedisClient` là các handle dùng chung
cho các domain service, còn `internal/app` giữ quyền sở hữu vòng đời kết nối; route
và handler không tự mở/đóng database hoặc khởi động worker. Transport WS
vẫn độc lập với LiveKit video.

Thứ tự dừng: drain HTTP → đóng/join WebSocket → hủy/join worker → đóng các
kho dữ liệu. Các goroutine không sống lâu hơn kết nối mà chúng sử dụng.
Nếu startup lỗi trước khi nhận traffic, tài nguyên đã mở vẫn được thu hồi.

Kiểm thử runtime dùng database SQL test, Mongo database có tên ngẫu nhiên và
Redis riêng qua `TEST_MYSQL_DSN`, `TEST_MONGO_URI`, `TEST_REDIS_ADDR`. Nó chạy
router thật, CORS/Studio/WS, chuyển một tin Redis sang Mongo, dừng ứng dụng và
kiểm tra socket/kết nối đã đóng. Kiểm thử API đầy đủ dùng `routes.Setup` để
bảo đảm việc chia nhóm giữ nguyên URL và quyền truy cập. Xem
[development.md](development.md), [realtime.md](realtime.md) và
[shipping.md](shipping.md).
