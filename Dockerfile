# syntax=docker/dockerfile:1

FROM golang:1.27.5-alpine AS build
# Версию Go задаёт go.mod. Если образ окажется старше, нужная скачается сама.
ENV GOTOOLCHAIN=auto CGO_ENABLED=0
WORKDIR /src
# Зависимости отдельным слоем: при правке кода они берутся из кеша.
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY migrations ./migrations
RUN go build -trimpath -ldflags="-s -w" -o /ledger ./cmd/ledger

# Внутри только корневые сертификаты, часовые пояса и пользователь nonroot.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /ledger /ledger
EXPOSE 8080
# Запись списком, без оболочки: иначе SIGTERM получила бы она, а не сервис.
ENTRYPOINT ["/ledger"]
