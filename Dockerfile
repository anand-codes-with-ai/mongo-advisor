# Release image, built by GoReleaser (dockers_v2) from the binaries it already
# built; not meant for `docker build` by hand. distroless/static has CA
# certificates (TLS to MongoDB) and runs as a non-root user.
FROM gcr.io/distroless/static-debian12:nonroot
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/mongo-advisor /usr/bin/mongo-advisor
ENTRYPOINT ["/usr/bin/mongo-advisor"]
