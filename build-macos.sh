#!/usr/bin/env bash
# 在 macOS 上构建可双击运行的 .app，并打包成 DMG。
# 用法：DEFAULT_SERVER=https://面板地址 ./build-macos.sh
set -euo pipefail
cd "$(dirname "$0")"

APP_NAME="LynkTokenHelper"
DISPLAY_NAME="领克凭据助手"
DMG_PATH="dist/LynkSignTokenHelper-macos.dmg"

VERSION="$(tr -d '[:space:]' < VERSION)"
if [[ ! "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "VERSION 必须为 v1.0.0 格式。" >&2
  exit 1
fi
SHORT_VERSION="${VERSION#v}"

LDFLAGS="-s -w"
if [ -n "${DEFAULT_SERVER:-}" ]; then
  LDFLAGS="$LDFLAGS -X=main.defaultServer=${DEFAULT_SERVER}"
fi

mkdir -p dist build/macos
export CGO_ENABLED=0
export GOOS=darwin
for ARCH in arm64 amd64; do
  GOARCH="$ARCH" go build -trimpath -buildvcs=false -ldflags "$LDFLAGS" -o "build/macos/${APP_NAME}-${ARCH}" .
done
lipo -create -output "build/macos/${APP_NAME}" "build/macos/${APP_NAME}-arm64" "build/macos/${APP_NAME}-amd64"
lipo -info "build/macos/${APP_NAME}"

APP_DIR="build/macos/${APP_NAME}.app"
rm -rf "$APP_DIR"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"
sed "s/__VERSION__/${SHORT_VERSION}/g" packaging/macos/Info.plist > "$APP_DIR/Contents/Info.plist"
printf 'APPL????' > "$APP_DIR/Contents/PkgInfo"
install -m 755 "build/macos/${APP_NAME}" "$APP_DIR/Contents/MacOS/${APP_NAME}"
cp README.md "$APP_DIR/Contents/Resources/README.md"
cp -R licenses "$APP_DIR/Contents/Resources/licenses"
cp LICENSE "$APP_DIR/Contents/Resources/licenses/LynkTokenHelper-LICENSE.txt"

# Apple 芯片要求可执行文件带签名，这里做本地 ad-hoc 签名（不代替 Apple 公证）。
xattr -cr "$APP_DIR"
codesign --force --sign - "$APP_DIR"
codesign --verify --strict "$APP_DIR"

STAGE_DIR="build/macos/dmg"
rm -rf "$STAGE_DIR"
mkdir -p "$STAGE_DIR"
cp -R "$APP_DIR" "$STAGE_DIR/"
ln -s /Applications "$STAGE_DIR/Applications"
cat > "$STAGE_DIR/首次打开说明.txt" <<'TEXT'
领克凭据助手 · macOS 安装说明
================================

1. 把 LynkTokenHelper.app 拖到右侧的 Applications 文件夹完成安装。
2. 首次打开：在「启动台」或「应用程序」中找到「领克凭据助手」，
   按住 Control 键点击图标，选择「打开」，再在弹窗中点「打开」。
   本应用未做 Apple 公证，直接双击会被系统拦截，这是正常现象。
3. 如果提示「已损坏，无法打开」，在「终端」执行一次：
   xattr -dr com.apple.quarantine /Applications/LynkTokenHelper.app
   然后重新打开。
4. 打开后会自动在默认浏览器中显示操作界面，日常使用不需要终端。
   界面右上角「退出」可立即结束工具；关闭网页后工具约 2 分钟内自动退出。
5. 再次双击图标会直接打开已在运行的界面，不会重复启动。

功能：账号密码登录、网页授权登录、仅本地获取、读取微信缓存、提交/换绑、检查更新。
暂不支持抓包模式，不修改系统代理，也不安装抓包证书。
状态目录：~/Library/Caches/LynkTokenHelper
TEXT

rm -f "$DMG_PATH"
hdiutil create -volname "$DISPLAY_NAME" -srcfolder "$STAGE_DIR" -ov -format UDZO "$DMG_PATH"
echo "已生成 $DMG_PATH"