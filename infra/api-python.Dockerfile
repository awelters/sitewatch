# Python API and worker image. One image; Compose selects `api` or `worker` as the command.
# Dependencies install from the hash-pinned, uv-exported requirements.txt.
FROM python:3.13-slim-bookworm@sha256:f0fa218d5b06f9b9235024fa061cde2cb141f726de52134471053d2d9b5324a3
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1 \
    SITEWATCH_FIXTURES_DIR=/app/fixtures/planet
WORKDIR /app
COPY services/api-python/requirements.txt ./
RUN pip install --no-cache-dir --require-hashes -r requirements.txt
COPY services/api-python/pyproject.toml services/api-python/README.md ./
COPY services/api-python/src ./src
RUN pip install --no-cache-dir --no-deps .
# Synthetic fixtures for fake mode; the provider verifies them against manifest.json at start-up.
COPY fixtures/planet /app/fixtures/planet
# Created before the volume mount so a fresh named volume inherits this ownership.
RUN useradd --system --uid 10001 --no-create-home sitewatch \
    && mkdir -p /data/artifacts && chown 10001 /data/artifacts
USER 10001
CMD ["python", "-m", "sitewatch", "api"]
