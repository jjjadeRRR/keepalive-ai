FROM python:3.12-alpine AS healthy
RUN pip install --no-cache-dir pg8000==1.31.5
WORKDIR /app
COPY app/app.py /app/app.py
COPY checker.py loadgen.py /app/
RUN adduser -D -u 10001 lab
USER 10001
ENV PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1
CMD ["python", "/app/app.py"]

# A genuine source-code regression, retained as an isolated image for P1 exercises.
FROM healthy AS regression
USER 0
RUN python -c 'from pathlib import Path; p=Path("/app/app.py"); p.write_text(p.read_text().replace("return unit_price * quantity", "return unit_price * (quantity // 0)"))'
USER 10001
