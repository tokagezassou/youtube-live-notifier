FROM golang:1.27-alpine AS builder
WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
# CGO_ENABLED=0: OS のライブラリに依存しない静的バイナリにする
# -tags timetzdata: タイムゾーン情報をバイナリに埋め込む
RUN CGO_ENABLED=0 go build -tags timetzdata -trimpath -o server main.go

# 実行イメージ：何も入っていない scratch に、バイナリと CA 証明書だけを置く
FROM scratch
WORKDIR /app

# HTTPS 通信に使う CA 証明書。ビルド用イメージのものを使うので、ビルドのたびに最新になる
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /app/server .

ENV TZ=Asia/Tokyo
ENV PORT=8080

# scratch にはユーザー情報がないため、数値の UID/GID で一般ユーザーとして実行する
USER 10001:10001

CMD ["./server"]