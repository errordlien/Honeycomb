# What code from chats runs in: Python with the usual data and document
# packages, Node, a shell, PowerShell, Terraform, and what Claude uses to work on
# Office files. Honeycomb starts one of these for each run, with nothing of the
# server's in it, and removes it afterwards. It has no network, unless the run was
# allowed some sites: then a second one runs internet.py, which is the way there.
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

FROM hashicorp/terraform:1.17.3 AS terraform

# PowerShell comes with .NET's SDK, along with the .NET it runs on. The modules
# check scripts without running them.
FROM mcr.microsoft.com/dotnet/sdk:10.0.405-noble AS dotnet
RUN pwsh -NoProfile -Command '$ErrorActionPreference = "Stop"; \
    Install-PSResource PSScriptAnalyzer -Version 1.25.0 -Scope AllUsers -TrustRepository; \
    Install-PSResource Pester -Version 6.3.0 -Scope AllUsers -TrustRepository' \
 && chmod -R a+rX /usr/local/share/powershell

FROM python:3.13-slim-trixie
# LibreOffice draws pages and works out formulas. The fonts are as wide as
# Office's own, so lines break in the same places.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      libreoffice-writer-nogui libreoffice-calc-nogui libreoffice-impress-nogui pandoc qpdf tesseract-ocr poppler-utils \
      fonts-liberation fonts-crosextra-carlito fonts-crosextra-caladea fonts-urw-base35 fonts-opensymbol fonts-noto-cjk fonts-noto-color-emoji \
      jq file zip unzip git curl \
 && rm -rf /var/lib/apt/lists/* \
 # Nothing in here may become root.
 && find / -xdev -perm /6000 -type f -exec chmod a-s {} +
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/npm
COPY --from=node /node_modules /node_modules
COPY --from=terraform /bin/terraform /usr/local/bin/terraform
COPY --from=dotnet /usr/share/powershell /usr/share/powershell
COPY --from=dotnet /usr/local/share/powershell/Modules /usr/local/share/powershell/Modules
COPY --from=dotnet /usr/share/dotnet/dotnet /usr/share/dotnet/dotnet
COPY --from=dotnet /usr/share/dotnet/host /usr/share/dotnet/host
COPY --from=dotnet /usr/share/dotnet/shared/Microsoft.NETCore.App /usr/share/dotnet/shared/Microsoft.NETCore.App
RUN ln -s /usr/share/powershell/pwsh /usr/local/bin/pwsh \
 && ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm && ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx
COPY --from=skills /skills /skills
COPY requirements.txt /opt/
RUN pip install --no-cache-dir --only-binary :all: -r /opt/requirements.txt
COPY run.py internet.py workspace.py tools.sh cell.py honeycomb_show.py require.mjs /opt/
ENV PYTHONPATH=/opt MPLBACKEND=module://honeycomb_show MPLCONFIGDIR=/opt/matplotlib PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 LANG=C.UTF-8 NODE_PATH=/node_modules
# Nothing here phones home, or offers updates to itself.
ENV DOTNET_ROOT=/usr/share/dotnet DOTNET_SYSTEM_GLOBALIZATION_INVARIANT=1 POWERSHELL_TELEMETRY_OPTOUT=1 POWERSHELL_UPDATECHECK=Off NO_COLOR=1 \
    CHECKPOINT_DISABLE=1 TF_IN_AUTOMATION=1 PIP_DISABLE_PIP_VERSION_CHECK=1 NPM_CONFIG_UPDATE_NOTIFIER=false NPM_CONFIG_FUND=false NPM_CONFIG_AUDIT=false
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
