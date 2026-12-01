# ==========================================
# 第一阶段：构建阶段
# ==========================================
FROM docker.io/library/golang:1.27-alpine AS builder

WORKDIR /build

# 1. 利用构建缓存，先拉取依赖 (取消注释才能真正命中缓存层)
COPY go.mod go.sum ./
RUN go mod download

# 2. 编译为无依赖静态二进制 (-trimpath 移除本机路径信息)
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o tallymind ./cmd/tallymind/main.go

# ==========================================
# 第二阶段：Distroless Debian 13 极简运行阶段
# ==========================================
# 内置 ca-certificates、tzdata 与 nonroot (UID 65532) 用户，无 shell/包管理器
FROM gcr.io/distroless/static-debian13:nonroot

ENV TZ=Asia/Shanghai

WORKDIR /app

# 保持文件属主为 nonroot (65532:65532)
COPY --from=builder --chown=65532:65532 /build/tallymind ./tallymind
COPY --chown=65532:65532 templates ./templates

EXPOSE 8080

# Distroless 无 /bin/sh，必须使用 JSON 数组格式的 ENTRYPOINT
ENTRYPOINT ["./tallymind"]