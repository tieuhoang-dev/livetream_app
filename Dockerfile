# --- Stage 1: Build ---
FROM golang:1.25-alpine AS builder

WORKDIR /app

# Cài git/ca-certificates phòng trường hợp tải module cần TLS
RUN apk add --no-cache git ca-certificates tzdata

# Tận dụng Docker layer cache cho dependencies
COPY go.mod go.sum ./
RUN go mod download

# Copy toàn bộ source code
COPY . .

# Build binary tĩnh (CGO_ENABLED=0 để chạy mượt trên alpine)
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o /app/server ./cmd/main.go


# --- Stage 2: Runtime ---
FROM alpine:3.21

WORKDIR /app

# Bắt buộc có ca-certificates để kết nối TLS/SSL (Azure MySQL, MongoDB, LiveKit, GHN API...)
# và tzdata để xử lý múi giờ Việt Nam
RUN apk add --no-cache ca-certificates tzdata
ENV TZ=Asia/Ho_Chi_Minh

# Copy binary đã build
COPY --from=builder /app/server ./server

# Copy file JSON tĩnh phòng trường hợp code đọc từ ổ đĩa thay vì //go:embed
COPY --from=builder /app/controller/services/provinces.json ./controller/services/provinces.json

# Tạo thư mục uploads (nếu app có lưu file ảnh tạm trên local)
RUN mkdir -p /app/uploads

# Mở port mặc định (đổi lại nếu app của bạn chạy port khác trong .env)
EXPOSE 8080

CMD ["./server"]