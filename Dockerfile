# rp-offline-tarifficator: multi-stage сборка, статический бинарник,
# distroless nonroot (CA-сертификаты, tzdata внутри; shell/curl/python нет).
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/rpot ./cmd/rpot \
    && mkdir -p /out/data

FROM gcr.io/distroless/static-debian13:nonroot
LABEL org.opencontainers.image.title="rp-offline-tarifficator" \
      org.opencontainers.image.description="Офлайн-тарификатор Почты России: кэширующий прокси v2 API tariff.pochta.ru" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.source="https://github.com/igrigorievit/rpot"
COPY --from=build /out/rpot /rpot
# Каталог данных с owner nonroot: named volume наследует права из образа.
COPY --from=build --chown=65532:65532 /out/data /data
VOLUME ["/data"]
EXPOSE 8080
USER nonroot:nonroot
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s CMD ["/rpot", "healthcheck"]
ENTRYPOINT ["/rpot"]
CMD ["serve"]
