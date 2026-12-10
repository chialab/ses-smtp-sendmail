# Built by GoReleaser (dockers_v2): binaries are pre-built in the context under $TARGETPLATFORM/.
FROM scratch
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/ses-smtp-sendmail /usr/bin/ses-smtp-sendmail
USER 65534:65534
EXPOSE 2525
ENTRYPOINT ["/usr/bin/ses-smtp-sendmail"]
CMD ["smtp"]
