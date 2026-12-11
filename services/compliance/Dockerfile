FROM golang:1.27 AS build
WORKDIR /src
COPY observability/ ./observability/
COPY compliance/ ./compliance/
RUN cd compliance && CGO_ENABLED=0 go build -o /compliance .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /compliance /compliance
EXPOSE 50068
USER nonroot:nonroot
ENTRYPOINT ["/compliance"]
