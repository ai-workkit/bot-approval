# 실행 파일은 scripts/build-image.sh가 이미지 밖에서 만든다. 시스템 인증서가 없어 https 상대의 CA를 파일로 준다.
FROM scratch
ARG TARGETARCH
COPY bin/image/${TARGETARCH}/approval-gate bin/image/${TARGETARCH}/approval-pubkey /
# 배포 도구(bot-migrate)가 이 이미지 안에서 읽는다
COPY migrations /migrations
USER 65532:65532
ENTRYPOINT ["/approval-gate"]
