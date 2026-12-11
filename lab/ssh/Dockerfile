FROM python:3.12-alpine
RUN apk add --no-cache openssh su-exec \
    && adduser -D -s /bin/sh lab \
    && passwd -u lab \
    && mkdir -p /home/lab/.ssh /home/lab/runtime \
    && chown -R lab:lab /home/lab \
    && chmod 700 /home/lab/.ssh
COPY sshd_config /etc/ssh/sshd_config
COPY service.py /opt/lab/service.py
COPY lab-service /usr/local/bin/lab-service
COPY entrypoint.sh /entrypoint.sh
RUN chmod 755 /entrypoint.sh /usr/local/bin/lab-service
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
EXPOSE 22 8080
ENTRYPOINT ["/entrypoint.sh"]
