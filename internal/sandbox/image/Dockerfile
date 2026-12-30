# What code from chats runs in: Python with the usual data and document
# packages, Node and a shell. Honeycomb starts one of these for each run, with no
# network and nothing of the server's in it, and removes it afterwards.
FROM node:24-trixie-slim AS node

FROM python:3.13-slim-trixie
RUN apt-get update \
 && apt-get install -y --no-install-recommends fonts-liberation fonts-noto-color-emoji poppler-utils jq file zip unzip git \
 && rm -rf /var/lib/apt/lists/* \
 # Nothing in here may become root.
 && find / -xdev -perm /6000 -type f -exec chmod a-s {} +
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY requirements.txt /opt/
RUN pip install --no-cache-dir --only-binary :all: -r /opt/requirements.txt && pip uninstall -y pip
COPY run.py cell.py honeycomb_show.py /opt/
ENV PYTHONPATH=/opt MPLBACKEND=module://honeycomb_show MPLCONFIGDIR=/opt/matplotlib PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 LANG=C.UTF-8
# Matplotlib looks through every font the first time. Once, here, will do.
RUN mkdir /opt/matplotlib && python -c 'import matplotlib.font_manager'
LABEL org.opencontainers.image.title="Honeycomb code sandbox" \
      org.opencontainers.image.source="https://github.com/errordlien/Honeycomb" \
      org.opencontainers.image.licenses="AGPL-3.0-only"
USER 10001:10001
WORKDIR /work
ENTRYPOINT ["python", "-I", "/opt/run.py"]
