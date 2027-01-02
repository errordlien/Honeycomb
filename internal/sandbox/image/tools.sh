#!/bin/bash
# Installs what some projects are built with, into $TOOLS, for as long as the
# workspace lasts: tools.sh java go dotnet. Each says which sites it needs.
set -euo pipefail
case $(uname -m) in
  x86_64) arch=amd64 jdk=x64 ;;
  aarch64) arch=arm64 jdk=aarch64 ;;
  *) echo "These aren't made for a $(uname -m)."; exit 1 ;;
esac
mkdir -p "$TOOLS/bin" "$(dirname "$SWARM_ENV")"
get() { curl -fsSL --retry 2 "$1"; }
for tool in "$@"; do
  [ -d "$TOOLS/$tool" ] && continue
  mkdir -p "$TOOLS/$tool.part"
  cd "$TOOLS/$tool.part"
  case $tool in
    java | java17 | java21)
      # api.adoptium.net, and GitHub, which has the files.
      version=${tool#java}
      [ -n "$version" ] || version=$(get https://api.adoptium.net/v3/info/available_releases | jq .most_recent_lts)
      get "https://api.adoptium.net/v3/binary/latest/$version/ga/linux/$jdk/jdk/hotspot/normal/eclipse" | tar xz --strip-components=1
      env="export JAVA_HOME='$TOOLS/$tool'" ;;
    go)
      # go.dev, which sends on to dl.google.com.
      get "https://go.dev/dl/$(get 'https://go.dev/VERSION?m=text' | head -1).linux-$arch.tar.gz" | tar xz --strip-components=1
      env="export GOTOOLCHAIN=local GOFLAGS=-buildvcs=false" ;;
    dotnet)
      # Microsoft's own script unpacks it twice, and there isn't the room.
      feed=https://builds.dotnet.microsoft.com/dotnet/Sdk
      version=$(get $feed/LTS/latest.version | tail -1 | tr -d '\r')
      get "$feed/$version/dotnet-sdk-$version-linux-${arch/amd64/x64}.tar.gz" | tar xz
      mkdir bin && ln -s ../dotnet bin/dotnet
      env="export DOTNET_ROOT='$TOOLS/$tool' DOTNET_CLI_TELEMETRY_OPTOUT=1 DOTNET_NOLOGO=1" ;;
    *) echo "There's no \"$tool\" to install."; exit 1 ;;
  esac
  cd "$TOOLS"
  mv "$tool.part" "$tool"
  for program in "$tool"/bin/*; do ln -sf "../$program" bin/; done
  echo "$env" >> "$SWARM_ENV"
done
