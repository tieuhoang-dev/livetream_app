# Chạy môi trường local

## Một lệnh chạy API và Redis

Cần Go 1.25 trở lên trên máy; MySQL và MongoDB dùng các kết nối trong `.env` và cần chạy sẵn. Mở Docker Desktop ở chế độ Linux containers nếu cần launcher tự bật Redis. Nếu Redis đã chạy và xác thực được, không cần Docker.

```sh
go run ./cmd/dev
```

Trên Windows, có thể double-click `start-dev.bat` ở thư mục gốc repo. Cửa sổ giữ lại thông báo nếu khởi động lỗi.

Lệnh nạp `.env`, ưu tiên biến môi trường đã đặt trong terminal. Nó kiểm tra Redis bằng `PING` có xác thực và dùng lại Redis đang chạy. Nếu Redis ở localhost chưa chạy, lệnh bật Redis qua `compose.dev.yml`, chờ sẵn sàng rồi chạy API. Redis từ xa không truy cập được hoặc xác thực thất bại sẽ báo lỗi; launcher không tạo Redis khác thay thế.

API được build vào `.dev/` rồi chạy trực tiếp. `Ctrl+C` dừng API và chỉ dừng Redis container mà lần chạy đó đã bật. MySQL/MongoDB và Redis được dùng lại vẫn tiếp tục chạy. Redis dùng volume để giữ dữ liệu khi dừng hoặc khởi động lại.

## `.env` cho Redis và LiveKit Cloud

Giữ các cấu hình MySQL/MongoDB, JWT, email hiện tại. Đặt thêm:

```dotenv
REDIS_ADDR=127.0.0.1:6379
REDIS_PASSWORD=
LIVEKIT_URL=wss://your-project.livekit.cloud
LIVEKIT_API_KEY=your-cloud-api-key
LIVEKIT_API_SECRET=your-cloud-api-secret
LIVEKIT_API_URL=
```

Lấy URL/key/secret từ project LiveKit Cloud của bạn. Để `LIVEKIT_API_URL` trống: backend tự suy ra HTTPS từ URL WSS của Cloud. Nếu chuyển từ server local, xóa giá trị `http://localhost:7880` hoặc `http://127.0.0.1:7880` cũ ở biến này. API secret chỉ đặt ở backend.

Launcher giữ nguyên các biến LiveKit trong `.env`; không tạo LiveKit container, không mở các cổng 7880/7881/7882, không gán `devkey/secret` và không gọi Cloud khi khởi động. Backend dùng cấu hình Cloud khi thực hiện các thao tác video. Bỏ trống cả bốn biến LiveKit sẽ tắt chức năng video như khi chạy API trực tiếp.

Redis container chỉ mở cổng trên `127.0.0.1`, mặc định 6379. Đổi cổng bằng `REDIS_ADDR=127.0.0.1:<port>`. Nếu đã chạy bản launcher cũ, có thể dừng LiveKit container cũ trong Docker Desktop; launcher mới chỉ quản lý Redis.

## Chỉ bật hoặc dừng dependencies

```sh
go run ./cmd/dev -services-only
go run ./cmd/dev -stop
```

`-services-only` để Redis container tiếp tục chạy và không chạy API. `-stop` chủ động dừng Redis thuộc Compose project hiện tại; không xóa volume, không dừng server native hoặc project Docker khác. Khi lần chạy API tiếp theo dùng lại Redis này, `Ctrl+C` sẽ để nó chạy tiếp.

Project mặc định là `livemart-dev`; đổi bằng `DEV_COMPOSE_PROJECT` nếu cần nhiều checkout. Redis volume thuộc project này. Tránh chạy nhiều API cùng lúc với cùng project/cổng.

## Khi không khởi động được

- **Docker chưa sẵn sàng:** mở Docker Desktop và đợi engine chạy; kiểm tra `docker info` và `docker compose version` trong terminal.
- **Redis đang có nhưng xác thực thất bại:** kiểm tra `REDIS_PASSWORD` có khớp Redis đang chạy. Launcher sẽ dừng tại đây.
- **Redis container không bật được:** xem thông báo Docker và kiểm tra cổng trong `REDIS_ADDR` có bị chương trình khác dùng không.
- **Video Cloud lỗi:** kiểm tra URL/key/secret Cloud trong `.env` và giá trị `LIVEKIT_API_URL` cũ; launcher không kiểm tra kết nối Cloud thay cho các API video.
- **MySQL/MongoDB không kết nối được:** kiểm tra database hiện tại và URL trong `.env`; launcher không tạo database thay thế.

Xem trạng thái/log khi cần (thay tên project nếu đã cấu hình khác):

```sh
docker compose -p livemart-dev -f compose.dev.yml ps
docker compose -p livemart-dev -f compose.dev.yml logs --tail=100
```

## Kiểm thử

```sh
go test ./...
```

Test Docker thật là opt-in, dùng project/cổng/volume riêng và tự xóa dữ liệu test. Ví dụ PowerShell:

```powershell
$env:DEVSTACK_DOCKER_TEST = "1"
go test ./internal/devstack -run TestDockerLifecycle -v -count=1
Remove-Item Env:DEVSTACK_DOCKER_TEST
```

Các test MySQL hiện có cần `TEST_MYSQL_DSN` trỏ đến database dùng cho test.


## Khởi động và dừng backend

`go run ./cmd` nạp `.env` nếu có; có thể chỉ dùng biến môi trường. Biến đã
đặt trong terminal luôn được ưu tiên. `DATABASE_URL`, `MONGO_URI`, `JWT_SECRET`
phải có; `PORT` mặc định 8080. `DATABASE_URL` nhận `mysql://user:password@host:port/database`
(password có ký tự đặc biệt cần URL-encode), hoặc DSN chuẩn của Go MySQL.
`MONGO_DATABASE` tùy chọn, mặc định vẫn `livestream_app`.

Startup mở MySQL và migrate, mở Mongo/import comment cũ/tạo index, mở Redis,
đăng ký router rồi chạy worker và nhận request. Lỗi ở bước nào được trả về
entrypoint kèm tên bước; kết nối đã mở được đóng lại. Lỗi tạo index Mongo
cũng dừng startup thay vì chạy tiếp với index chưa sẵn sàng.

Ctrl+C/SIGTERM dừng nhận HTTP và chờ request hiện tại tối đa 10 giây, đóng
WebSocket qua root service, hủy/join worker chat và kiểm tra tín hiệu live,
rồi mới đóng Redis/Mongo/MySQL. Worker Redis đang chờ đọc có thể cần khoảng
5 giây để thoát. Launcher dev chuyển tín hiệu cho API trước khi dừng Redis
mà nó sở hữu; sau 25 giây mới buộc dừng child bị treo. Trên Windows, console
Ctrl+C được gửi tới child cùng console.

## Trusted Proxies và IP Rate Limit

Mặc định `TRUSTED_PROXIES=` (trống) nghĩa là API chỉ lấy IP của kết nối trực tiếp, không tin `X-Forwarded-For` từ client. Nếu đặt API sau reverse proxy, cấu hình IP hoặc CIDR thực tế của các proxy đáng tin, cách nhau bằng dấu phẩy. Ví dụ minh họa (không phải IP của Render):

```dotenv
TRUSTED_PROXIES=10.0.0.2,10.0.1.0/24
```

Proxy ở biên phải loại bỏ giá trị X-Forwarded-For do client tự gửi hoặc xây dựng chuỗi đúng từ IP kết nối đã xác thực; hạn chế truy cập trực tiếp vào origin nếu kiến trúc yêu cầu. Backend chỉ tin X-Forwarded-For khi peer trực tiếp được cho phép. Không dùng CIDR toàn Internet (0.0.0.0/0, ::/0) hoặc tùy tiện tin cả mạng nội bộ. Cấu hình không hợp lệ làm startup thất bại. Nếu dùng Render hoặc dịch vụ managed proxy, xác minh IP/CIDR của peer và cách nhà cung cấp xây dựng header trước khi bật; để trống có thể khiến nhiều client chia sẻ một IP proxy và một bucket.

Kiểm thử cấu hình:

```sh
go test ./internal/app -run TestTrustedProxy -v
```

## HTTP API rate limits

Mọi endpoint dưới /api (kể cả WebSocket handshake) đi qua IP bucket (60 burst, 15 token/s) rồi global bucket (200 burst, 100 token/s) trước AuthMiddleware. Cấu hình bằng API_RATE_IP_CAPACITY, API_RATE_IP_RATE, API_RATE_GLOBAL_CAPACITY, API_RATE_GLOBAL_RATE. Đây là mức khởi đầu để load test, không phải công suất đã đo. IP bị chặn không tiêu thụ global quota; global quota không thay thế WAF, bảo vệ băng thông hay giới hạn concurrency. Static, TestStudio và OPTIONS không chịu quota API. Redis lỗi trả 503; vượt quota trả 429. Cấu hình Trusted Proxies đúng trước deploy sau proxy.

Các bucket riêng: users IP 5/1; profile user 5/1; product owner user 10/2; public product/live reads IP dùng chung 30/10; orders/sales user dùng chung 20/5; pay/refund dùng chung 5/1; quote 5/1; livestream user 20/5; media token 5/1; reverse geocode 3/0.2; WebSocket handshake IP 10/1 (capacity/rate). Message WebSocket sau upgrade có quota riêng (xem dưới).

```sh
go test ./internal/app -run TestAPIRate -v
go test ./middlewares -run TestRedisTokenBucket -v
```
Test Redis thật chỉ chạy khi có TEST_REDIS_ADDR trỏ vào Redis test riêng. Test nghiệp vụ TestConnectedAPI stub kết quả script để tránh quota làm nhiễu; không dùng stub ở runtime.

## Xác thực JWT trước khi truy vấn tài khoản

HTTP protected routes đăng ký qua protectedGroup: kiểm tra chữ ký HS256, exp và UUID; chạy mọi quota theo User ID đã xác thực từ token; sau đó mới tải tài khoản MySQL, kiểm tra IsVerified và Status=active rồi gắn userID, username, user vào Gin context. Controller không được chạy nếu bất kỳ bước nào từ chối. VerifiedUserIdentifier chỉ dùng cho rate limit, không dùng để cấp quyền. UserIdentifier vẫn lấy danh tính tài khoản đã kiểm tra. WebSocket Authenticate tiếp tục kiểm tra cả JWT lẫn tài khoản; quota theo message chạy trước Authenticate. Không thay đổi JWT format, quyền sở hữu nghiệp vụ hay quota cũ.

```sh
go test ./middlewares -run TestAuth -v -count=1
go test ./routes -run TestProtectedRoutes -v -count=1
```

## WebSocket message rate limit và HTTP body limit

HTTP và WebSocket dùng chung internal/ratelimit. Mỗi message JSON đi qua giới hạn cục bộ mỗi connection (120 burst/60 mỗi giây; ngắt kết nối nếu vượt), rồi Redis IP 120/30, authenticate IP 5/0.2, user đã xác thực 40/10, quota command và global WS 400/200. Quota chat.send 10/2, comments.send 5/2, live.create 2/0.05, live.media 5/1 và shipping.quote 5/1 dùng chung với HTTP tương ứng, shipping catalog/stations 15/3. Tên command không tạo key tùy ý. Redis lỗi trả result 503, vượt quota Redis trả result 429 với request_id. Đây là giá trị khởi đầu chưa benchmark; giới hạn số connection đồng thời và Origin allowlist vẫn là công việc riêng.

HTTP API giới hạn body thông thường 64 KiB, bao gồm chunked và dữ liệu thừa. Hai route upload ảnh POST /api/products/images và POST /api/users/me/avatar cho phép ảnh 10 MiB + 64 KiB multipart overhead (file tối đa 10 MiB). Body vượt giới hạn trả 413, upload không ghi file nếu bị vượt. ReadTimeout HTTP 30 giây; WebSocket tiếp tục dùng deadline riêng. Giữ giới hạn frame 64 KiB. Không đổi route hoặc định dạng dữ liệu.

Chạy một lượt trên Redis test đã khởi động: `go test ./... -count=1` (đặt TEST_REDIS_ADDR trước nếu cần test Lua thật). MySQL/Mongo integration vẫn opt-in. 

## Test runner toàn bộ backend

Mở Docker Desktop (Linux containers, Compose v2 hỗ trợ up --wait) rồi chạy từ repo:

```sh
go run ./cmd/test
```

Mặc định dựng MySQL 8.4, MongoDB 7 và Redis 7 trong project Docker riêng có UUID, cổng loopback ngẫu nhiên, database livestream_test và dữ liệu mới. Đợi healthcheck, xác minh SQL và Redis rỗng, chạy go test -p 1 -v -count=1 -timeout=15m ./..., lưu security-test.log, trả exit code khác 0 nếu có lỗi và dọn đúng project/volume kể cả khi test fail. Không đọc .env ứng dụng hay lấy TEST_* từ terminal. Lần đầu Docker có thể phải tải image. Không chạy đồng thời hai runner trong cùng checkout vì dùng chung log.

Copy .env.test.example thành .env.test nếu muốn điều chỉnh. Mặc định không cần file này. Chỉ dùng TEST_MYSQL_DSN, TEST_MONGO_URI, TEST_REDIS_ADDR từ file khi chọn -external; DEVSTACK_DOCKER_TEST=0 để tắt test lifecycle Docker. Chế độ external bắt buộc endpoint literal loopback, SQL database tên kết thúc _test, SQL và Redis DB 0 rỗng, Mongo standalone riêng không auth và không có database ứng dụng. Không dùng tunnel tới production, không dùng dịch vụ đang phục vụ dev hoặc production; runner không xóa dữ liệu external, nên tạo database/Redis test mới trước mỗi lượt. Không tự động đọc .env production. Log có thể chứa dữ liệu fixture, không commit log.

```sh
go run ./cmd/test -unit
go run ./cmd/test -external
go run ./cmd/test -race
```

-unit chạy nhanh không cần dịch vụ, cố ý skip integration; -race cần CGO compiler (Windows cần GCC phù hợp). Kiểm tra SKIP trong log vì test có thể có điều kiện riêng. Quota test nghiệp vụ vẫn stub Redis; test Lua Redis thật và application lifecycle dùng Redis thật. Nếu Docker cleanup lỗi, runner in tên project chính xác để kiểm tra; không dọn toàn bộ Docker.

## Phase 2A: account login quota và OTP cooldown

Tái sử dụng internal/ratelimit.Allow, không sửa Lua. Login kiểm tra bucket login_email (HMAC-SHA256 email lowercase/trim với JWT_SECRET, domain separation) trước MySQL, rồi login_account theo UUID thật trước bcrypt. Mỗi bucket capacity 5, refill 1 token/60s; tính cả lần đăng nhập thành công, không hoàn token. ID account chống biến thể email tương đương dưới collation SQL. Quota theo email không thay đổi email lưu DB; xoay JWT_SECRET cũng thay đổi key email. Redis lỗi fail closed 503; hết quota 429, Retry-After 60 (giới hạn trên bảo thủ). Các giá trị là policy khởi đầu, chưa load test.

OTP issuance dùng chung bucket otp_resend theo email đích (capacity 1, refill 1 token/60s) cho đăng ký mới, POST /api/users/password/reset-request và endpoint mới POST /api/users/verify/resend với JSON {"email":"user@example.com"}. Reset/resend chỉ lấy email từ tài khoản đã tìm thấy, không gửi đến chuỗi alias do client nhập. Resend chỉ dành cho tài khoản pending chưa xác minh, thay thế mã cũ với hạn 15 phút. Verify dùng conditional update để tránh xác nhận mã cũ sau khi resend. Cooldown giữ nguyên nếu lỗi gửi mail, tránh retry liên tục khi kết quả gửi không rõ. Registration vẫn gửi email bất đồng bộ theo hợp đồng cũ. Không thay đổi API response thành công cũ. FE chưa tích hợp nút resend mới. Chưa chống enumeration hay cấp quota gửi mail toàn hệ thống; các mục này sẽ làm riêng.

Chạy `go run ./cmd/test` để kiểm thử đầy đủ.

### OTP Attempt Limit

Mỗi OTP xác minh hoặc đặt lại mật khẩu chỉ có 3 lượt thử hợp lệ về định dạng (6 chữ số ASCII). Redis Lua reserve nguyên tử trước bcrypt, không hoàn lượt, không refill. Key otp_attempt:<purpose>:<user UUID>:<SHA256 của bcrypt hash đã salt>; OTP mới có hash mới kể cả trùng mã 6 số. TTL tuyệt đối theo thời hạn OTP, không gia hạn bởi request. Mã sai lượt 1/2 giữ lỗi 400; sai lượt 3 hoặc gọi sau khi đã hết 3 lượt trả 429 otp_attempts_exhausted (không Retry-After, phải xin OTP mới). Mã đúng lượt 3 vẫn hợp lệ. Các request đã được reserve trong 3 lượt có thể hoàn thành đồng thời; conditional SQL update vẫn bảo đảm single-use và không chấp nhận mã cũ sau resend. Redis lỗi trả 503, không chạy bcrypt. Không đổi schema. Redis phải giữ key OTP trong toàn bộ hạn hiệu lực (không eviction hoặc mất dữ liệu); flush/restart mất dữ liệu có thể reset counter, production cần persistence và noeviction hoặc cơ chế lưu bền bổ sung. Cooldown gửi lại vẫn 60s; giới hạn cấp OTP dài hạn chưa triển khai. Không gửi email thật trong test.

## Phase 2B: Credential Protection

User model ẩn tất cả password/OTP hash và OTP expiry khỏi JSON; PublicProfile allowlist chỉ ID, username, avatar (WS identity sử dụng projection này). Không thay đổi DB schema. Auth queries dùng GORM silent logger, app access logger không in query string, recovery không dump request/header/panic value; mail provider không log body/email. SQL logger chung đã ParameterizedQueries. Không bảo đảm mọi log của external proxy/provider được che; cần cấu hình riêng, query token vẫn tồn tại để tương thích cho đến phase session.

Login email không tồn tại và sai password cùng 401 invalid_credentials; dummy bcrypt cost 10 và synthetic account bucket cho email không tồn tại; account UUID bucket vẫn dùng cho tài khoản thật. Tài khoản đã xác minh nhưng không active bị từ chối. Chưa xác minh với password đúng vẫn trả 400 user_not_verified. Register duplicate email/username trả cùng 200 generic như đăng ký mới; OTP reset-request/resend trả 200 generic cả khi tài khoản không đủ điều kiện, cooldown áp dụng cả email không tồn tại. Email gửi bất đồng bộ với tối đa 32 tác vụ đồng thời, hết slot 503, lỗi provider chỉ log generic. Không bảo đảm email đã gửi khi 200, không retry/durable queue. Giữ 3 attempt/OTP, lỗi OTP thiếu/expired/không phù hợp đều 400 invalid_otp, exhausted vẫn 429 nên còn side channel về challenge tồn tại. Timing chỉ giảm khác biệt (SQL write, bcrypt cost cũ, alias quota, saturation vẫn có thể khác), không khẳng định chống enumeration tuyệt đối. Public username/ID từ nghiệp vụ không phải dữ liệu cần ẩn.

ValidatePassword tại service register/reset trước DB/OTP: >=15 Unicode codepoints, <=72 UTF-8 bytes, không ép composition, blocklist nhỏ + mẫu lặp <=4 ký tự; chưa tích hợp breach corpus. Login không áp dụng min length mới để tương thích tài khoản cũ. FE cần cập nhật lỗi 401/validation và thông báo generic. Chạy go run ./cmd/test trước merge.

Profile update uses a targeted column update instead of Save(user) to avoid overwriting concurrent credential changes. Verification/reset updates recheck account status at write time. Registration resolves the stored email before applying cooldown when the account already exists, preserving the shared bucket for SQL-equivalent aliases.

## Phase 2C — Hybrid session security

JWT access 5 minutes, absolute session 7 days, max 5 active sessions/account (oldest revoked). Fixed policy constants initially. Legacy 12-hour JWT and query-string tokens rejected; all clients must log in again. JWT requires HS256, iss livemart-api, aud livemart-client, sub/user_id, sid, jti, iat, exp. Ordinary API auth only validates signed claims, not MySQL/Redis session state (existing Redis quotas remain). Claims may be stale for up to 5 minutes. Sensitive routes (profile, payment/refund, shipping-settings write, LiveKit media-token, session management) check durable session; WebSocket authenticates against DB once and live.media checks again. Logout/reuse/reset closes matching sockets locally and via Redis Pub/Sub; if events missed JWT expiry closes sockets. Already-running business requests and LiveKit-issued grants are not retroactively canceled. Refresh rows retained until absolute expiry; cleanup hourly. Login rechecks password hash under user row lock, rotation/revocation lock user first; reset updates password and revokes all in one transaction. Reuse revokes family even if simultaneous refresh is from same client. No grace period.

HTTP contract: POST /api/users/login returns token (legacy alias), access_token, expires_at, session_id; refresh raw only in Secure HttpOnly SameSite=Strict host-only cookie livemart_refresh Path=/api/users. POST /api/users/refresh requires cookie + X-Session-Request: 1; returns rotated cookie and access token. POST /api/users/logout, /logout-all, GET /api/users/sessions, DELETE /api/users/sessions/:id use Bearer JWT and active session. Refresh/management no-store. Logout clears cookie for current/all. Session list only own active sessions. Prefer same-origin HTTPS reverse proxy; cross-origin CORS explicitly configure SESSION_ALLOWED_ORIGINS with exact origins; credentials included. Cross-site cookies still blocked by SameSite=Strict. Local test HTTP uses manually carried cookie; use HTTPS for browser. FE keep access token in memory, use credentials include, serialize refresh across tabs (Web Locks + BroadcastChannel or equivalent), don't blindly retry refresh after lost response, reconnect WS with new token before expiry, clear state on logout/401 invalid_session. FE repo and Studio/Postman not migrated here. No refresh token in JSON. CORS changes require deployment config. No complete stateless instant revocation for ordinary APIs; access remains valid <=5min. Run go run ./cmd/test before merging.

Session revocation Pub/Sub is best effort (no durable delivery). WS closes at exact access expiry even when idle; a reconnect with a revoked session is rejected. Existing authenticated connections may survive a missed event until expiry. Access token and cookie changes require frontend integration before production rollout. Run tests for JWT claims, real SQL concurrent refresh, real Redis notification, and WS session isolation/idle expiration.

## Phase 3A — Infrastructure configuration

Use APP_ENV=production on deployed API (GIN_MODE=release also implies production when APP_ENV is unset). Startup validates exact HTTPS SESSION_ALLOWED_ORIGINS (include the public same-origin FE even behind a proxy), nontrivial JWT_SECRET >=32 bytes (generate a cryptographically random secret), Redis address/auth/transport, trusted proxies and rate limits before opening storage. No wildcard origins. Development/test allow exact same-origin based on direct request scheme/host, plus explicitly configured origins. HTTP API and WS upgrade reject invalid Origin, including null and duplicate headers; native clients without Origin still use normal authentication/rate limits. Cookie routes additionally reject origin-less cross-site requests. Never trust forwarded host/proto for origin checks. CORS credentialed and explicit; not a substitute for authentication.

ENABLE_TEST_STUDIO=false default in every mode; set true explicitly in development/test only. Production refuses to start if enabled. Gin release mode enforced in production. API responses no-store; HSTS one year on production/direct HTTPS, no includeSubDomains/preload; nosniff, DENY framing, no-referrer, Permissions-Policy and scoped CSP. Studio CSP permits development API connections only while enabled; frontend must set its own HTML CSP/permissions policy. Uploads retain caching behavior. HTTP header cap 32 KiB (Go's parser has implementation overhead).

Redis: REDIS_TLS=true uses certificate validation, TLS >=1.2 and host verification; REDIS_USERNAME optional. Production requires password; remote plaintext is rejected unless REDIS_PRIVATE_NETWORK=true explicitly acknowledges actual network isolation. Loopback can use plaintext. Verify private network and TLS at hosting provider. MySQL/Mongo connection checks remain mandatory; TLS/private transport for them is deployment configuration, not enforced by this change. HTTPS termination at trusted edge is required; HSTS does not encrypt traffic itself. No DB schema changes. No FE changes. Existing test runner strips new environment settings.

## Phase 3B — OTP issuance and image upload

All registration, verification resend and password reset-request paths share existing 60s email cooldown and atomic rolling Redis quotas: 5/email/hour, 10/email/24h, 30/IP/hour (IPv6 /64), OTP_GLOBAL_DAILY_LIMIT=100 per 24h default. Counts admitted issuance requests including duplicates/nonexistent destinations and provider failure; does not guarantee number of delivered emails. All windows reserve atomically, no partial long-window charge, no reset at calendar boundary. A denied long-window request can consume the short cooldown; 429 otp_issuance_limit has no fixed Retry-After. Redis loss/eviction may reset counters, availability errors fail closed. Configure Redis persistence/noeviction.

Image upload: 10 MiB input and output, max 4096 each dimension and 8 million pixels, decode-config before full decode, only genuine JPEG/PNG, normalize by re-encoding (JPEG quality 85, PNG lossless) removing metadata/trailing bytes. WebP rejected until safe decoder support is added (FE rebuild can convert to PNG/JPEG). Two concurrent upload parses/decodes per instance, excess 503. Single file only, UUID-generated filenames. MySQL upload_allocations and upload_quota_locks migrate automatically; serialize global/per-user admission via shared row lock, charge actual normalized bytes, max 100 MiB/200 files per account and 2 GiB/10000 files across newly allocated uploads; 429 user quota, 507 global quota. Product upload now checks durable session. Failed writes release reservation only after confirmed cleanup; crash/ambiguous write may leave conservative reservation or orphan. Existing files are not included in ledger; quotas are allocation limits, not filesystem free-space monitoring. No automatic deletion of accepted assets: product/order snapshots and existing URLs may reference them. Need shared persistent storage for multiple replicas; current filesystem is local. Safe reference-aware GC, migration/backfill and crash reconciliation are separate work. Tests compare decoded images rather than original bytes.

Hidden staging paths under /uploads are denied by the app router. Staging files are not intended to be served by a separate unfiltered static-file server.

## Phase 3B — WebSocket connection limits

Existing handshake and message token buckets remain. Before upgrade reserve IP (IPv6 /64, IPv4-mapped IPv6 normalized) and global membership; after successful JWT/session authentication atomically promote to user and session membership without a second IP/global charge. Defaults 10/IP, 5/user, 3/session, 1000/global, configurable WS_CONNECTION_*_LIMIT (1..100000), startup validation. Each connection has a random lease ID; Redis sorted-set score is expiry, server TIME, all keys same hash tag. Admission prunes expired entries and checks all scopes before adding. Renewal every 15s with 60s TTL, 2s operation timeout and conservative local monotonic deadline. Renewal never recreates expired/missing membership. Any renewal failure closes socket; release on normal close, failed upgrade, expiry, shutdown; if unavailable/crash, membership expires. Authentication quota denial replies 429 and leaves socket a guest; no private identity assigned. Handshake denial 429 before upgrade; Redis failure 503. Public subscriptions still allowed on admitted guests. Local pending Redis admission cap 64 per instance. Requires one shared Redis primary, noeviction and reliable clocks; Redis failover/data loss/eviction can temporarily lose reservations until surviving connections detect missing leases. Not a network-layer DDoS solution; use edge connection limits as well. No DB migration, no FE changes. FE must handle 429/503 and reconnect with bounded backoff.

## Phase 3C — private chat queue protection

Redis 7 single primary (existing chat_messages/chat_workers; DLQ chat_messages:dead_letter). All replicas must use same limits, one consumer group only. Stop all old workers before upgrade; older code does not obey admission or ownership fencing. Atomic XLEN admission for source and DLQ: defaults 5000 and 1000 entries, no MAXLEN/XTRIM, no expiry or automatic deletion of pending/unread/DLQ data. CHAT_QUEUE_CAPACITY, CHAT_QUEUE_DLQ_CAPACITY (1..100000), CHAT_QUEUE_WORKERS (default 8, 1..32) validated at startup. Full source or DLQ -> 503 chat_queue_full, no queued event for rejected sends. Redis outage -> 503 chat_storage_unavailable. Max 4000 Unicode characters/16000 bytes, temp ID <=64 bytes. Queue count not an exact Redis memory budget. Use noeviction and persistence, monitor memory/XLEN/XPENDING, provision disk. Acknowledged producer writes still depend on Redis durability; ambiguous enqueue retry may duplicate messages with new IDs (client request idempotency is separate).

Workers read one item at a time with unique consumer names across replicas. Mongo upsert by immutable message fields / unique _id is safe on redelivery; existing status preserved. Atomic owner-checked XACK+XDEL only after successful persistence or DLQ transfer. Separate XAUTOCLAIM loop retries entries idle >=30s, normal Mongo operation timeout 10s; malformed entries immediately quarantined, failed writes moved at delivery >=5. DLQ full leaves source pending, rejects new sends; no silent data deletion. Delivery counter includes claims/crashes, so not a literal count of completed Mongo attempts; exhausted items can be processed again if DLQ move failed. DLQ can contain a message whose Mongo write committed but timed out, reconcile by ID before replay. No automatic replay, alerting or operator UI. Drain/export DLQ securely (contains private message content); never XTRIM live stream, never XGROUP DELCONSUMER with pending entries. Legacy acknowledged-but-not-deleted entries are not blindly removed; operator must inspect group state before deleting proven completed entries. Graceful shutdown removes only its own zero-pending consumers atomically; stale consumer metadata after crashes needs separate maintenance. Existing live comments are synchronous and unaffected. Redis Cluster not supported for these legacy two stream keys. No DB schema changes; per-instance 8 workers + one recovery loop; no claim of exactly-once end-to-end delivery.

## Phase 3C — structured security audit

Security events use Go log/slog JSON to stdout (kind=security_audit), no DB/Redis calls or log files. Closed event and scope vocabulary; only canonical server-side UUIDs, normalized trusted client IP, HTTP status and optional count. Never pass raw URLs, request IDs, command names, errors, tokens, passwords, OTP, cookies, email or message content. Session creation, replay revocation, logout and password reset recorded after committed transactions; HTTP rejections, account/OTP quota, WS admission/lease loss, upload denial, queue full and committed DLQ moves instrumented. A generic HTTP status hook covers remaining 401/403/413/429/503; specific HTTP hooks suppress generic duplicates. WS handshake errors may also appear as HTTP rejections; do not interpret event count as unique incidents. Production disables unbounded Gin access logs; dev logs only status/latency. Other operational logs remain separate.

Fixed per-process 60 events/minute per event type (not per IP/user); next admitted event in a new window carries suppressed_previous_window. No unbounded per-user map, no full log queue or per-request storage. Suppressed details are intentionally lost, and suppression counts may not flush if no further event or process dies. This is best-effort security telemetry, not tamper-evident/compliance audit; stdout may block if collector stalls. Configure secure external collection, access restrictions, retention/rotation and alerting; IP and IDs are personal data. No new dependency, migration or FE change. Test output includes audit JSON; old unstructured panic and session notification failure messages replaced.

## Phase 4A — authorization and privacy

All private HTTP routes (33 at time of review) require a live durable session after signature verification and existing quotas. Public catalog/live routes remain public; ordinary token parsing remains stateless. This deliberately tightens the earlier five-minute revocation window for private HTTP requests; each admitted private request adds one indexed SQL validation (2s timeout). WS validates each private command and rechecks authenticated sessions at the existing lease renewal interval (~15s), as a fallback if revocation pubsub is missed. Already in-flight work may complete; this is not transactional fencing of every mutation. SQL unavailable fails closed; idle authenticated sockets close on failed periodic validation. Previously issued LiveKit tokens are out of scope for 4A (4D). Private topics user:/messages: also require identity match in the transport. Order notifications now share sellerOrders authorization, including legacy mixed-seller orders. Checkout checks that live catalog product belongs to live seller even if inconsistent legacy data exists.

User persistence model JSON exposes only id, username, avatar; private fields and nested wallet/user associations are hidden. Raw live model omits stream_url, product model omits internal price_at_purchase; existing explicit views still expose their intended fields. Order delivery snapshots remain accessible to authorized buyer and seller by design; no privacy policy change to fulfillment. Strict JSON profile mutation rejects unknown fields including role/status/user_id, rather than silently ignoring; other existing allowlisted DTOs continue ignoring legacy unknown fields where required by current tests. No new seller/admin role policy: current verified users can act as buyers/sellers, with resource-level ownership, as in existing business model. No migrations or FE changes. Remaining Phase 4 work covers transactional authorization races, financial/state rules, LiveKit grant revocation and full concurrency verification.

## Phase 4B-1 — business database integrity

MySQL 8.0.16+ with enforced CHECK constraints is required (test stack MySQL 8.4). Startup first runs the existing product_id reference migration, then checks legacy duplicate groups and invalid quantities before adding missing business constraints. Includes soft-deleted catalog products. Existing valid constraints are verified from information_schema and skip the redundant full data scan. Duplicate groups, negative/null stock or nonpositive/null item quantity cause startup to fail with table/rule/count; no auto-delete, merge or stock correction. Existing legacy reference migration retains its previous backfill behavior. AutoMigrate creates unique uq_payment_order (payments.order_id), uq_live_product (livestream_id,product_id), verifies existing idx_order_request (user_id,request_key); NULL request keys remain allowed until 4B-2. Adds order_items(order_id,product_id), order_items(product_id), orders(livestream_id,status) indexes. Named, enforced CHECK rules on both stock_quantity fields >=0 and order_items.quantity >0 are installed and verified separately. Existing nonunique live-product index is retained on upgrade (new unique name), not destructively dropped. Existing same-name conflicting or unenforced constraints fail closed. These constraints enforce at most one payment/allocation, not existence or cross-table consistency. No blanket FK changes, no financial/state constraints yet. MySQL DDL implicitly commits; stop writers, back up and migrate using a single instance before starting replicas. Partial DDL can remain on failure; after manual reconciliation restart to resume idempotently. Never run automatic repair in production. No FE/API change in this phase.

## Phase 4B-2 — transaction and order idempotency

POST /api/orders now requires non-nil UUID request_id (400 request_id_required for missing, invalid_checkout_request for malformed/nil); /api/orders/quote does not require it. FE must generate one UUID per logical checkout and reuse the same key and normalized payload for retries, never generate a fresh key on timeout. Existing NULL request keys remain valid historical rows; no schema change. Product/live/request UUIDs canonicalized before hashing; the expected_total remains a quote precondition, not a fingerprint field, matching previous semantics. Old hashes from noncanonical product/live UUID spellings may conflict rather than create a duplicate. Same buyer/key/hash returns committed order, different fingerprint ->409. Recheck committed order after preparation or SQL failure (including insufficient stock and ambiguous commit), no additional mutation; concurrent initial quotes may still call carrier more than once and a failure before another transaction commits can require client retry. No new-order notification on replay. Notifications remain best effort after commit, not a durable outbox.

Write transaction helper uses READ COMMITTED, shared 8s SQL deadline, at most 3 attempts and short jittered backoff. Retry callback failures only for InnoDB deadlock 1213 (transaction aborted) or 1205 lock wait timeout after explicit successful rollback. No retry of failed commit, other SQL/network errors or domain errors. Exhausted ->503 transaction_busy, deadline ->504 request_timeout. SQL callbacks only; quote/network/event work remains outside. Checkout and HTTP pay/cancel/refund propagate request context; other existing context-less inventory methods retain their signature and use the bounded SQL deadline. Live mutation takes live lock first; order mutation discovers authorized immutable live reference, locks live before order, and rechecks order scope/reference. Allocation and catalog stock locks under live lock; multi-product restoration sorted by product_id. Replay lookup is non-locking with unique index as final guard. Catalog checkout does not lock existing orders for replay. This reduces avoidable lock inversions, does not guarantee deadlock freedom; true deadlock/failure injection and broader concurrency verification continue in 4B-3. Payment/refund repeat requests keep existing state conflict semantics, not new generic idempotency keys. No external payment or refund processing added. No FE rewrite in this phase.

## Phase 4B-3 — concurrency and failure verification

Tests exercise real InnoDB 1213 with two transactions taking opposite row locks (barrier after both first writes), and real 1205 with a pinned connection and session lock timeout of 1s; assert exactly one retry, rollback of prior writes, and final row values. Session timeout restored afterward, random fixture tables dropped. Requires MySQL deadlock detection enabled (default test stack). Existing injected-error tests remain. HTTP integration tests race eight payments then eight refunds; exactly one success per operation, others 409, matching Order/Payment and conserved stock. Four rounds each of concurrent live end vs checkout and end vs refund plus a forced end during carrier quote before transaction, verify closed allocation, catalog stock, committed order and cancel after close. Test-only GORM callbacks fail after successful delivery/payment insert, stock update, order status update and refund stock restoration; verify all writes roll back, no orphan rows, retry succeeds, no private order event queued on rollback or replay, correct event on commit. WebSocket command response is a FIFO barrier for synchronous queued events, not a durability guarantee. No production fault-injection switch. All tests run against the disposable test runner, not production. This is bounded functional concurrency coverage, not a benchmark or proof of race/deadlock freedom; race detector and prolonged load testing remain Phase 5. Payment/refund here are internal status transitions, not gateway transactions.

## Phase 4C-1 — monetary and checkout integrity

Keep existing DECIMAL columns and numeric JSON DTOs. Shared internal/money validates canonical nonnegative two-decimal float64 values at the current API/storage boundary and performs subtotal, fee conversion and total arithmetic in bounded int64 hundredths of VND. Unit cap 99,999,999.99 VND (DECIMAL(10,2)); retain existing order cap 1,000,000,000,000 VND, below DECIMAL(15,2) max. No silent rounding of representable sub-cent values; raw JSON precision already lost during float64 decoding cannot be recovered. Carrier whole-VND declaration/COD rounding-up policy unchanged; total and component fees bounded, zero fee allowed, no assumption that components sum to carrier total (discounts/additional fees possible). Independent live sale price can exceed catalog price; retain discount_price field name and original snapshot. POST /api/orders requires expected_total (including zero) and request_id; missing total ->400 expected_total_required, invalid ->400 invalid_checkout_request, different actual total ->409 checkout_changed. Quote endpoint remains optional. On replay the original request hash remains unchanged for historical compatibility; matching buyer/key/hash also requires confirmed total to match the committed order. A replay with a different total returns checkout_changed, not a new order. Client must preserve original confirmed total and UUID on uncertain outcomes, obtain new quote and explicitly confirm before a new logical order. No signed quote or guarantee of fee lifetime; carrier is queried again for new checkout. Existing orders not migrated; old clients/Test Studio must send expected_total to create or replay. Payment/refund validation and financial reconciliation deferred to 4C-2/3. No price cap relative to catalog, no new wallet/gateway.

## Phase 4C-2 — local financial state integrity

Shared internal/finance.Check is a pure issue-code validator intended for reuse by 4C-3. On authorized pay/cancel/refund, lock live/order as before, then payment, ordered items and delivery; validate snapshot before mutation and restore stock using validated items. Validate nonnegative bounded amounts via internal/money; item sum, subtotal + shipping, payment amount, state agreement, supported stored method, nonempty valid items and saved shipping quote total/components. Missing snapshots on no-request-key legacy orders are classified legacy_snapshot_incomplete; missing snapshots block state changes until manual reconciliation (never guess historical shipping). Missing payment preserves HTTP 404 payment_not_found; other financial issues ->409 financial_integrity_violation. Seller scope rejects mixed/empty orders before validation; buyer cancellation can detect empty items. State constants and CanTransition centralize pending->paid/cancelled, paid->refunded. Payment confirmation records actual supported method (manual/cod/bank_transfer, trimmed); a change between supported methods remains permitted, no recalculation or overwriting quote/amount. Refund remains full local status transition; no actual transfer/gateway, partial refunds or wallet. Refund reason max 255 runes enforced in service. Audit after final transaction result, bounded existing logger, sanitized actor/order UUID, first issue code and issue count, no amounts, reason, PII or raw errors. Post-commit event unchanged.

Migration adds enforced CHECKs for nonnegative catalog/live/item prices, order total/subtotal/shipping and payment amount, order/payment allowed states and payment method allowlist (SQL comparison uses DB collation; service validates canonical exact strings). Nullable legacy subtotal/shipping remain nullable; no cross-table CHECK, no relative live/catalog price requirement. Existing preflight rejects invalid existing rows without repair; metadata verification handles MySQL character-set introducers on literals. Old tables missing nullable subtotal/shipping can acquire them via AutoMigrate. Backup and single migration writer as in 4B-1. Cross-table historical discrepancies are not auto-fixed or scanned during startup; 4C-3 will provide read-only reconciliation.

## Phase 4C-3 — read-only financial reconciliation

Run the independent CLI against an explicitly selected MySQL database using SELECT-only credentials for orders, payments, order_items and order_deliveries. It never loads .env, falls back to DATABASE_URL, migrates, starts workers, uses Redis/MongoDB/GHN, calls a gateway, locks rows for update, or repairs records. Set RECONCILE_DATABASE_URL in the process environment (same mysql:// or native driver DSN format as DATABASE_URL; keep credentials out of commands/logs/version control). Use TLS when connecting remotely.

```sh
go build -o reconcile ./cmd/reconcile
./reconcile -batch 100 -timeout 60s > financial-report.jsonl
```

Windows: build with `go build -o reconcile.exe ./cmd/reconcile`, run `reconcile.exe -batch 100 -timeout 60s > financial-report.jsonl` in CMD. In PowerShell use `./reconcile.exe`. For convenience `go run ./cmd/reconcile` also works but go run collapses a nonzero program exit code into its own exit code. Built binary exit codes: 0 = complete clean scan, 2 = complete scan with discrepancies/legacy incomplete/orphans, 1 = incomplete or operational error. A complete report ends with a JSON summary containing complete=true; never treat partial output as clean. Output is JSON Lines (one finding per affected order, one per orphan, then summary). Report only sanitized record/order IDs, entity and issue codes; no addresses, names, phones, notes, request keys or raw amounts. Canonical UUIDs are preserved; malformed IDs are represented as SHA-256 digests. Treat the report as private operational data.

Shared finance.Check validates stored amounts, item sums, state/method and shipping snapshots; detects missing payment/items/delivery and incomplete legacy snapshots. Extra scan checks duplicate payments (legacy schema) and orphan payments/items/delivery. It does not check external transfers, real refunds, current catalog prices, inventory or live permissions. An order with only legacy_snapshot_incomplete is counted separately; mixed legacy+other issues counts as inconsistent. Issue counts are per finding, not per individual field. Summary categories are mutually exclusive and sum to orders_scanned; orphan records counted independently. No inference about fraud or automatic repair.

One REPEATABLE READ READ ONLY transaction on InnoDB provides a single MVCC snapshot across all batches and orphan scans, with no FOR UPDATE. Keyset pagination (1-500 orders, default 100) and batched child reads; each child query is capped at 10,001 rows, and exceeding 10,000 aborts as incomplete (reduce batch; unusually large single order needs manual review). No silent truncation. Findings streamed instead of accumulating all records. Deadline default 60s (1s–10m), signal cancellation, one DB connection; a blocked output sink may delay return. A long MVCC snapshot can retain undo history, so run on an appropriately provisioned replica or during low traffic and monitor load. Scope is a full scan of one database at snapshot time; writes committed afterward require another scan. No automated scheduling or HTTP endpoint. No schema changes.

Integration tests use random-prefix disposable MySQL tables: valid and zero totals, several mismatch codes, legacy-only/mixed, missing children, duplicate payment, multiple orphan types, keyset pagination, unchanged rows, privacy, MySQL 1792 read-only rejection, concurrent writer between batches, new scan sees new commit, output failure and cancellation. Test runner strips RECONCILE_* credentials from inherited environment.

## Phase 4D-1 — media access and app session binding

Media issuance via HTTP media-token and WS live.media now passes the authenticated session ID to the service (not a client-supplied field). Under the existing bounded business transaction, lock user -> session -> livestream, verify active verified user and unrevoked unexpired matching session, owner for publisher, active live, then persist a unique LiveMediaBinding per room/session and sign locally. No remote calls while SQL locks held. Tokens only returned after commit, same room-specific grants as before, 90s maximum initial TTL capped by app session expiry. Viewer identities are viewer-<opaque binding UUID>-<random tab UUID>; no user/session ID in tokens. Same publisher session reuses current opaque seller-<generation UUID>; another authorized session takes over with a new generation; switching back rotates again. Old publishers cannot renew the live. Only one logical publisher authorized at a time; actual media may overlap until polling removes old participants. Viewer tokens remain independent, one binding row for all tabs in that app session/room. Migrate adds live_media_bindings and two nullable hidden publisher binding/generation columns on livestreams, no destructive migration. Legacy connected identities are not authorized by new registry; reconnect with a fresh app token after deployment. Stop old application instances before rollout. FE/Test Studio must not rely on old seller-<user ID> or viewer identity format.

Active-room lifecycle polling now reads complete bounded ListParticipants response (1 MiB, max 4096 participants), reloads active SQL live state, verifies registered bindings against durable sessions/users in one bounded query; only the current valid publisher with published camera/mic renews presence. Invalid/unknown/revoked/expired/cross-room/obsolete identities are removed using room-scoped roomAdmin token. No SQL locks during control calls. Max 16 removal attempts per room/pass, publisher identities prioritized, 8s overall per-room context; next scan checks again even if a prior remove succeeded, including cached-token replay. DB/API error does not authorize or refresh unverified publisher; existing expiry policy remains, valid publisher can renew even if unrelated removal fails. Renewal timestamp cannot regress across workers. App logout/revoke/reset/refresh replay stops new issuance immediately after revocation commits; connected participants are removed on a subsequent successful scan, not synchronously. LiveKit self-hosted does not invalidate already-issued or refreshed tokens, so reconnect between scans is possible; no claim of immediate cryptographic revocation. The current worker only scans active SQL lives; durable ended-room cleanup/replay sweep, registry garbage collection, concurrency quotas and worker scaling remain 4D-2. Real LiveKit verification is 4D-3. Source: https://docs.livekit.io/frontends/reference/tokens-grants/ .

Startup validates any configured LiveKit settings: exact ws/wss and http/https origins (no credentials/query/path/wildcard), production requires public wss and HTTPS control or literal loopback HTTP, independent >=32-byte secret with diversity heuristic, reject devkey and known placeholders. All four variables absent disables media without preventing non-media startup; partial configuration fails. Dev localhost and fixture keys remain supported. No new required environment variables. Tests use HTTP LiveKit fixtures and real MySQL/session state, not actual media streams.

## Phase 4D-2 — lifecycle and durable media cleanup

End transaction atomically closes inventory allocations, changes SQL live state and makes a durable cleanup job due on the same livestream row. Legacy ended rows with NULL completion/due are eligible automatically; no destructive migration. End API tries immediately after commit, then returns media_closed=false when not completed; retries use a 5s exponential delay capped at 5m, no finite attempt cutoff. Successful completion means DeleteRoom returned 200/404 (or media is unconfigured); it does not prove a room cannot reappear. Job state uses a 30s SQL claim lease and opaque fencing token; only matching unexpired claim can finalize. Crashes retry after lease expiry. External calls outside transactions, at-least-once deletion (idempotent, not exactly once); a timed-out request can have succeeded remotely. Repeated end preserves stock and ended_at; completed job status is cached until sweep detects a recreated room. Explicit repeated end can retry pending job before backoff. Background cleanup batches 32, four workers, 45s pass deadline, 10s job context, HTTP timeout 4s. No new Redis dependency.

Registry sweep uses a 60s SQL lease across instances, 20s context. Bounded ListRooms (1MiB, max4096 entries) with roomList grant; requeues completed jobs only for canonical livemart rooms matching known ended SQL rows. Does not delete unknown/missing SQL rooms or other tenants' rooms. A shared LiveKit project should use distinct room namespace/credentials per deployment; no guarantee against reconnect between sweeps, large/oversized room listings or provider outage. GC removes at most 500 bindings per sweep if live no longer active or session revoked/expired/missing; keeps valid active bindings. Legacy room identities remain subject to 4D-1 enforcement. Active worker selects up to32 due rooms by oldest persisted check due time, four workers, 75s deadline, 30s per-room SQL claim and fencing; schedules next check 15s after completion, uses database UTC clock for leases/due dates. The explicit ReconcileLivestreams helper bypasses due-time filtering but is still bounded and leased. No hard guarantee each live checked every15s; backlog/provider latency can delay inspection and trigger expiration under existing grace policy. Tune quota to measured capacity. Stale worker cannot renew/end a newer claim; remote side effects cannot be fenced by SQL. Registry sweep and cleanup have separate goroutine from active inspection. SQL lease claims shared across instances; simultaneous workers may contend or select same candidates but only one claim wins.

LIVE_ACTIVE_SELLER_LIMIT default32 and LIVE_ACTIVE_GLOBAL_LIMIT default100, both 1..1000 and seller<=global. Admission transaction serializes count and create via shared SQL row (READ COMMITTED); ending frees slot when committed, quota counts start rows even if grace expired; existing over-limit rows not forcibly ended. All application instances must use identical quota configuration and old versions must be stopped before rollout. Errors live_seller_limit/live_global_limit HTTP/WS429. Limits are configurable operational defaults, not measured capacity. New additive fields and live_coordinations table; no new dependencies. Test runner strips inherited LIVE_ACTIVE_* values. Back up and stop concurrent migration writers. LiveKit test HTTP stubs only; actual media server verification deferred 4D-3.

## Phase 4D-3 — livestream verification

Default `go run ./cmd/test` retains the isolated MySQL/Mongo/Redis suite and adds deterministic stale-inspection/cleanup-claim tests and comment lock contention against real MySQL/Mongo. The tests pause media HTTP requests, simulate a newer claim, ensure SQL writes are not held by remote calls, and verify old workers cannot finalize newer claims. The comment test pauses the locked read, observes real MySQL NOWAIT error 3572, injects a real Mongo validation rejection, and verifies lock release/no persisted rejected comment/ended room rejects comments. This does not establish atomicity across MySQL and Mongo; an ambiguous SQL commit after Mongo persistence remains possible, and the comment lock can delay checkout/end by Mongo latency. No change to comment architecture in this verification phase.

Optional real WebRTC verification (Windows native LiveKit server executable, e.g. 1.13.11; Docker Desktop still required for database fixtures):

```powershell
go run ./cmd/test -media -livekit-bin "C:\\path\\to\\livekit-server.exe"
```

If livekit-server is on PATH, omit -livekit-bin. Do not start another server manually for the test. The runner starts a native child with random loopback signalling/TCP/UDP ports, random test keys, temporary config and clean environment, waits for readiness, then kills/waits for the child on exit. Random port reservation is best effort; bind conflict fails rather than reusing another server. Native process avoids Docker Desktop NAT for RTC. Child server logs are suppressed to avoid credential exposure. Only disposable Docker mode supports -media. The real test requires a clean media server and no leftover active SQL lives. The SDK (v2.15.0, Go 1.25) and Pion are resolved in a temporary Go module with local app replacement; production dependencies and tracked files unchanged. First run needs network for dependency download and can take longer; standard Go checksum verification applies, resolved module graph is not yet locked by committed go.sum. Optional media test is not included in ./... without -media and runner explicitly reports when omitted. -race can be combined if CGO toolchain supports it.

The real test uses actual app-issued tokens, SDK WebRTC connections and generated Opus silence (no camera/microphone access); waits for real RTP at viewer; checks viewer publish denied, correct room, active publisher track and lease renewal, revoked viewer removed without removing publisher, cached viewer replay rejected or removed, current publisher revocation, control endpoint failure with durable SQL end, cleanup recovery, cached publisher replay after end rejected or swept. A rejected replay is recorded separately, not claimed to exercise successful replay. Direct service calls supplement existing HTTP/WS tests. Actual control/RTC connectivity and SDK compatibility must pass locally; the implementation environment cannot run the native LiveKit/Docker suite. Loopback test does not cover public NAT/TURN, packet loss, multi-node SFU or production capacity; use later system verification. No production schema or business logic changes.

### LiveKit Cloud verification (alternative to native server)

Create a separate empty LiveKit Cloud test project at https://cloud.livekit.io/ and generate an API key and secret for it. Copy .env.test.example to .env.test if absent, then set TEST_LIVEKIT_CLOUD_DEDICATED=true, TEST_LIVEKIT_CLOUD_URL=wss://<test-project>.livekit.cloud, TEST_LIVEKIT_CLOUD_API_KEY and TEST_LIVEKIT_CLOUD_API_SECRET. .env.test is ignored by Git. Never paste credentials into logs/chat, commit them or use production credentials; a project being empty is not proof it is non-production. Run `go run ./cmd/test -media-cloud` from repo root. No local livekit-server executable required. Cannot combine with -media, -unit or -external; database fixtures remain disposable Docker services. Cloud credentials are passed only to the SDK test child, never the normal suite. The same RTP, permissions, revocation, failure injection and cleanup tests run against Cloud. Cloud supplies STUN/TURN infrastructure; WebRTC still requires working client networking and may produce ICE warnings. Usage may count toward Cloud plan quotas/cost. The room is randomly named; initial ListRooms must be empty; only fixture UUID room is created/cleaned, and backend sweep matches only ended rows in disposable SQL. No Cloud project deletion or global purge. A failed cleanup is reported; on process crash/manual kill inspect test project and remove any leftover test room. Logs redact exact credentials and compact JWT-shaped strings, not a comprehensive secret scrubber. Cached replay connect errors are reported as failure to connect, not proof of Cloud token revocation. Cloud-specific revocation can differ from self-hosted; see https://docs.livekit.io/frontends/reference/tokens-grants/. Native mode remains available. Cloud mode has not yet been executed; verify locally before declaring it PASS.

## Phase 5A — bounded observability and low-load baseline

No public metrics or profiling endpoint. The process-local registry always collects bounded cumulative counters/histograms for HTTP (registered route template + allowlisted method + status class, separate 429/503), successful WS upgrade and command reply generation (registered commands or _unknown), slow-client send queue closure, media control calls, live inspection/cleanup attempts, chat delivery attempts/Mongo upsert and comment service latency. WS command timing starts after decoded frame, includes application limit/dispatch time until reply is queued, not socket delivery or subscription snapshot time; a reply may never be delivered if a client disconnects. WS HTTP route excludes successful connection lifetime, failed handshakes may appear in HTTP status counts; transport failures without a result are not included in WS reply counters. Worker success is the function outcome (may be no-op/unclaimed or DLQ), not proof each business job completed. Media control duration includes local settings/signing/parsing and may include disabled-media no-op. No request payload, raw URL, UUID, token, SQL statements or raw errors in telemetry. Registry hard cap 1024 series with dropped observation counter; fixed non-cumulative disjoint histogram buckets <=1,2,5,10,20,50,100,200,500,1000,2000,5000,10000,30000 ms and overflow. Count/sum/max and buckets are individual atomic counters; snapshots are approximate during concurrent writes, cumulative since process start, not reset per sample. Derive interval RPS and bucket quantiles from differences (sum of disjoint buckets; quantiles approximate upper bounds), not from cumulative totals. Counters bounded in memory, no per-request external network call. No new dependency.

Optional OBSERVABILITY_INTERVAL_SECONDS=0 (default off) or 5..300; e.g. 30 writes one JSON snapshot per interval to application logs. Collector records Go runtime heap_alloc/heap_sys/go_sys, goroutines, GC count and total pauses, Go scheduler CPU-capacity/idle cumulative seconds (estimates, not OS CPU/RSS), instance-local active WS, sql.DBStats (WaitDuration is nanoseconds), Redis pool stats, Redis chat stream length including pending/unread and DLQ length, active lives, ended cleanup pending/due and oldest due-time lag. Queue/SQL gauge reads bounded by separate 2s contexts; missing/failed samples omitted and explicitly named unavailable (not zero). DB count/lag queries may add load; tune interval and monitor. Snapshot process-local metrics must not be summed across workers blindly: SQL/Redis queue and live gauges are shared, WS/runtime are local. Sampling stops before resources close. Mongo pool metrics, OS RSS/CPU, actual media packet throughput, distributed aggregation/Prometheus and pprof are not yet implemented; add in later measurement/load work if justified. No new port, no production auth change.

Run `go run ./cmd/test -baseline` in repository root. This runs normal regression suite, then a separate build-tagged baseline test process with disposable Docker MySQL/Mongo/Redis; no real LiveKit or production credentials. It seeds 20 catalog products, warms up four reads, sends 40 alternating GET products/livestreams requests paced ~5/s (one in flight), then 5 real WebSocket lives.list commands paced ~2/s. Captures before/connected/after server telemetry and client nearest-rank p50/p95/p99/max, completed HTTP requests per elapsed second, checks metric counts and WS active gauge returns to zero. The small sample p95/p99 are noisy, useful for smoke baseline only. Existing rate limits unchanged, no write workload, video media, sustained concurrency, chaos or performance acceptance thresholds. Do not use these numbers to estimate production capacity; Phase 5B will test load and resource consumption. Run -media-cloud separately when testing real media. Baseline logs are included in security-test.log; no new tracked artifact. The runner only permits -baseline in disposable Docker mode, incompatible with -unit/-external/-media/-media-cloud. Baseline and full regression have not been executed in authoring environment; verify on local machine.


## Phase 5B-1 — progressive HTTP and database load

From the repository root with Docker Desktop running, use `go run ./cmd/test -load-http`. This first runs regression, then a build-tagged load test against disposable loopback MySQL/Mongo/Redis. No production settings, external endpoints, video, or cloud credentials. Do not run against dev/production. Logs are in security-test.log.

The default mixed mode sends 80% reads (products/livestreams) and 20% authenticated stock increments through the real router, using 512 fixture users, sessions, products and synthetic client IPs. Only the loopback test router trusts forwarded IPs, and only the global quota is raised in this test process. All route/user quotas, JWT/session checks, Redis Lua and actual SQL transactions remain active. The protected mode uses default quotas and a single IP; a quota stop is not a database capacity finding. Alternative workloads (run independently, fresh disposable services each time):

- `go run ./cmd/test -load-http -load-mode=read`: HTTP read-only.
- `go run ./cmd/test -load-http -load-mode=write`: authenticated stock updates across products (may reach the per-user quota).
- `go run ./cmd/test -load-http -load-mode=hot`: direct business service calls competing on one stock row; no HTTP/auth/rate-limit overhead. Rates are operations/s.
- `go run ./cmd/test -load-http -load-mode=protected`: single-IP real-policy read workload.

Stages target 5, 10, 25, 50, 100, 200, 400, 800, 1200, 1600 and 2000 arrivals/s for 10 seconds each, with 2 seconds rest. Open-loop pacing with 256 in-flight cap; skipped arrivals are counted, no unbounded backlog. Stop immediately scheduling on >=10 hard errors and >=5% of completed calls, otherwise finish the current stage and break without increasing if unexpected errors or 429 exceed 1%, p95 exceeds 250ms or p99 exceeds 1000ms (overall or per operation with >=20 samples), skipped arrivals exceed 5%, successful goodput falls below 95% target, Redis pool timeout increases or telemetry fails. Thresholds are provisional test policy, not production SLOs. Last passed and first failed stage are reported; reaching the safety ceiling is right-censored, not proof of maximum capacity. In-flight work drains before reporting; HTTP timeout 3s, business transaction deadline 8s. A threshold stop is a valid measured result; stock mismatch, dropped metrics, setup/regression failures are test failures. Every stage checks aggregate fixture stock change equals successful increments; timeout with ambiguous commit can fail integrity and needs investigation. No next stage after break.

Reports `[load5b1]` configuration/stage_start/stage/summary include attempted/completed/status counts, goodput, client p50/p95/p99/max, per-operation latency, 50ms sampled pool peaks, Phase 5A runtime/SQL/Redis snapshots and MySQL global lock waits/time/deadlocks when available. MySQL status values are cumulative (subtract before/after except Threads_running); may include workers and sampling. Added bounded transaction attempt/total/retry counters to existing registry; retry eligible and retry scheduled are different, not all retryable errors are retried. No production retry behavior changed. Per-request and SQL statement logging suppressed only in load process; generator and server share process/host, so Go runtime includes generator and Docker storage resources/OS RSS are not measured. Mongo is initialized but this workload does not exercise Mongo writes; chat/comment throughput belongs to 5B-2. Checkout/idempotency contention remains covered by regression, not this progressive stock workload. No production capacity claim from this local benchmark. This suite requires local execution to verify compilation and runtime behavior.


## Phase 5B-2 — progressive WebSocket and chat queue load

Run `go run ./cmd/test -load-ws` with Docker Desktop from repository root. The runner executes regression once, then four separate tagged test processes, reusing only the disposable test dependency stack. Each mode creates unique fixture accounts/sessions and Mongo database; queue must drain before proceeding. Alternatively use `-ws-mode=idle`, `chat`, `comments`, or `queue`. No external or production endpoints. LiveKit disabled. Logs: security-test.log, [load5b2] records.

- Idle: authenticated real sockets, synthetic unique IPs via test-only trusted loopback, 10/50/100/250/500/750/1000/1200 connections, 10s observation per stage, sequential admission, default 1000 global connection cap. Measure upgrade+authentication client latency, live sockets, runtime and pool snapshots; release and verify local gauge and Redis global lease. A policy 429 is not a physical capacity finding. Not a long soak or reconnect storm.
- Chat: 128 senders and 128 subscribed receivers, real chat.send, 5/10/25/50/100/150/200/250/400 commands/s, 10s stages; measure command ACK, exact intended receiver event count, event latency, queue peak and drain. The message.queued event is emitted on enqueue, not durable persistence. Independently verify exact Mongo marker and ID set after drain.
- Comments: 128 senders and 16 subscribers in one fixture live, same command ramp, real comments.send synchronous Mongo persistence and fan-out. Verify all acknowledged markers persisted, no duplicates or wrong recipient events. This exercises the shared SQL live-row lock and Mongo sequence allocation, not video.
- Queue: direct QueueDirectChat business service calls (no WebSocket quota or transport), 5..2000 operations/s, real recipient SQL lookup, Redis admission and 8 workers. Verify persisted IDs and queue/DLQ. After ramp, stop disposable workers, temporarily set queue capacity 32, send 40, require 32 accepted and 8 rejected, restart workers and require complete drain and matching Mongo documents.

The WS command and connection policies are unchanged (global message 200/s, 1000 connections, per-IP/user limits). Only global HTTP handshake quota is raised inside the isolated test; synthetic IPs are accepted only by its private loopback server. Queue direct mode distinguishes service capacity from WS policy ceiling. Never change production protection. The open-loop 5B-1 scheduler bounds in-flight work and counts skips; each WS sender permits one outstanding request, so generator/serialization saturation is possible. Thresholds same as 5B-1 (p95 250ms, p99 1000ms, unexpected/429 >1%, goodput <95%, skips >5%, early stop on hard errors), plus missing receiver events, receiver p95 >250ms, drain >5s, disconnect, telemetry failure or Redis pool timeout. Stop at first failed stage per workload; next independent mode still runs. Fatal harness/integrity failure stops runner. Queue drain has hard 60s deadline. Samples include telemetry before/after, pool peaks and 200ms queue samples. Backpressure uses deliberately reduced capacity and does not establish default 5000 limit throughput. Persistence verification after drain gives batch completion/drain time, not per-message Mongo latency. Server and clients share process/host. No production capacity claim. Slow-reader, reconnect storm and fault injection belong to subsequent stress/recovery phase; prolonged resource leaks to soak phase.
