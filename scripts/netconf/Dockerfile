FROM m.daocloud.io/docker.io/alpine/socat:latest
RUN apk add --no-cache python3 py3-pip py3-paramiko py3-lxml && pip install --break-system-packages ncclient
WORKDIR /lab
ENTRYPOINT ["python3"]
