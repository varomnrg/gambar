FROM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS build
WORKDIR /src
ARG VERSION=dev
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/gambar ./cmd/gambar && mkdir -p /out/data

# Debian slim instead of distroless: gambar reads the text in images with the tesseract program.
# Packages come from a fixed Debian snapshot at exact versions; apt checks them against Debian's
# signed release files, so plain http is safe.
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
ARG SNAPSHOT=20261201T000000Z
RUN rm -f /etc/apt/sources.list.d/debian.sources \
 && echo "deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/${SNAPSHOT} bookworm main" > /etc/apt/sources.list \
 && apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates=20230311+deb12u1 \
      tesseract-ocr=5.3.0-2 libtesseract5=5.3.0-2 liblept5=1.82.0-3+b3 \
      tesseract-ocr-eng=1:4.1.0-2 tesseract-ocr-ind=1:4.1.0-2 tesseract-ocr-osd=1:4.1.0-2 \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/gambar /gambar
COPY --from=build --chown=65532:65532 /out/data /data
ENV GAMBAR_DATA_DIR=/data GAMBAR_PRIVATE_ADDR=:8080 GAMBAR_OCR=tesseract GAMBAR_OCR_LANGS=eng+ind

USER 65532:65532
VOLUME /data
EXPOSE 8080 8081
ENTRYPOINT ["/gambar"]
