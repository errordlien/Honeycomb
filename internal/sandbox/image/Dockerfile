# What code from chats runs in: Python with the usual data and document
# packages, Node, a shell, and what Claude uses to work on Office files.
# Honeycomb starts one of these for each run, with no network and nothing of the
# server's in it, and removes it afterwards.
FROM node:24-trixie-slim AS node
WORKDIR /
COPY package.json package-lock.json /
RUN npm ci --omit=dev --ignore-scripts --no-audit --no-fund && rm -rf /node_modules/.cache

# Anthropic's instructions and scripts for Word, Excel, PowerPoint and PDF files,
# the ones Claude works by. They're under the Apache License 2.0, which is in
# each folder. This is a commit, so what's in here changes only when this line
# does: https://github.com/anthropics/skills
FROM python:3.13-slim-trixie AS skills
ARG SKILLS=719bc4d770751e89b8937629f83a2f87bcdef070
RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates
RUN git init -q /src && cd /src \
 && git fetch -q --depth 1 https://github.com/anthropics/skills "$SKILLS" && git checkout -q FETCH_HEAD \
 && mkdir /skills && for s in docx pptx xlsx pdf; do test -s "skills/$s/LICENSE.txt" && cp -r "skills/$s" /skills/ || exit 1; done \
 && echo "From https://github.com/anthropics/skills at $SKILLS, unchanged." > /skills/SOURCE.txt && chmod -R a+rX /skills

FROM python:3.13-slim-trixie
# LibreOffice draws pages and works out formulas. The fonts are as wide as
# Office's own, so lines break in the same places.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      libreoffice-writer-nogui libreoffice-calc-nogui libreoffice-impress-nogui pandoc qpdf tesseract-ocr poppler-utils \
      fonts-liberation fonts-crosextra-carlito fonts-crosextra-caladea fonts-urw-base35 fonts-opensymbol fonts-noto-cjk fonts-noto-color-emoji \
      jq file zip unzip git \
 && rm -rf /var/lib/apt/lists/* \
 # Nothing in here may become root.
 && find / -xdev -perm /6000 -type f -exec chmod a-s {} +
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /node_modules /node_modules
COPY --from=skills /skills /skills
COPY requirements.txt /opt/
RUN pip install --no-cache-dir --only-binary :all: -r /opt/requirements.txt && pip uninstall -y pip
COPY run.py cell.py honeycomb_show.py require.mjs /opt/
ENV PYTHONPATH=/opt MPLBACKEND=module://honeycomb_show MPLCONFIGDIR=/opt/matplotlib PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 LANG=C.UTF-8 NODE_PATH=/node_modules
# Matplotlib and fontconfig look through every font the first time. Once, here, will do.
RUN mkdir /opt/matplotlib && python -c 'import matplotlib.font_manager' && fc-cache -f \
 # The only place to write is /work, and much expects /tmp.
 && rm -rf /tmp && ln -s /work/.tmp /tmp
LABEL org.opencontainers.image.title="Honeycomb code sandbox" \
      org.opencontainers.image.source="https://github.com/errordlien/Honeycomb" \
      org.opencontainers.image.licenses="AGPL-3.0-only"
USER 10001:10001
WORKDIR /work
ENTRYPOINT ["python", "-I", "/opt/run.py"]
