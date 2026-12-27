# 小云助手 iOS 未签名 IPA（TrollStore）

把线上 H5 封装成轻量原生 `WKWebView` 应用，Bundle ID 固定为 `com.cloud.xyzs`，应用显示名为「小云助手」。

- **技术栈**：Swift + `WKWebView`，纯原生、无第三方依赖
- **系统要求**：iOS 14.0+，仅 iPhone，仅竖屏
- **签名**：不签名、不上架、不需要 Apple 开发者账号或证书
- **安装方式**：未签名 IPA，使用 **TrollStore（巨魔商店）** 安装

> 这是未签名应用，不能通过 App Store、TestFlight 或普通签名工具安装；需要设备已安装支持当前系统版本的 TrollStore。

## 功能

- 加载线上 H5，后端更新后不需要重新发版
- 登录态 Cookie 持久化（`WKWebsiteDataStore.default()`）
- 顶部加载进度条
- 断网 / 服务器错误时显示原生错误页，支持重试和更换服务器地址
- 支持 WKWebView 左滑前进/后退手势
- 站外链接交给系统 Safari 打开
- 拦截 `/wx/oauth` 公众号授权路径，提示在微信中打开公众号完成绑定
- 仅允许 HTTPS，ATS 禁止任意明文加载
- 首次启动未配置服务器地址时弹窗输入，保存后记住地址

## 服务器地址配置（不要把真实域名提交到公开仓库）

服务器地址在构建时通过 `APP_BASE_URL` 注入，未配置时首次启动弹窗手动输入。

- **Xcode / xcodebuild**：覆盖 `APP_BASE_URL=https://your-domain.example` 构建设置
- **XcodeGen**：在 `project.yml` 的 `settings.base` 中修改 `APP_BASE_URL`（只改本地，不要提交真实域名）
- **GitHub Actions**：可在仓库 Actions Variables 中配置 `APP_BASE_URL`（不提交到代码）；公开仓库不建议写真实域名，建议留空由 App 首次启动输入

## 本地构建（需要 macOS + Xcode + XcodeGen）

```bash
cd ios_app
brew install xcodegen
xcodegen generate

xcodebuild \
  -project XiaoYunHelper.xcodeproj \
  -scheme XiaoYunHelper \
  -configuration Release \
  -sdk iphoneos \
  -destination 'generic/platform=iOS' \
  -derivedDataPath build \
  CODE_SIGNING_ALLOWED=NO \
  CODE_SIGNING_REQUIRED=NO \
  CODE_SIGN_IDENTITY="" \
  CODE_SIGN_ENTITLEMENTS="" \
  DEVELOPMENT_TEAM="" \
  APP_BASE_URL="" \
  build
```

打包成 TrollStore 可识别的未签名 IPA：

```bash
rm -rf Payload dist
mkdir -p Payload dist
cp -R build/Build/Products/Release-iphoneos/XiaoYunHelper.app Payload/
zip -qry dist/xiaoyun-ios-unsigned.ipa Payload
```

产物：`ios_app/dist/xiaoyun-ios-unsigned.ipa`。

## GitHub Actions 云端构建

`.github/workflows/ios-unsigned.yml` 在 `macos-15` runner 上执行：

1. 安装 XcodeGen 并生成 Xcode 工程
2. `xcodebuild` Release 无签名构建 `iphoneos`
3. 将 `XiaoYunHelper.app` 放入 `Payload/` 打成未签名 IPA
4. 上传 artifact：`xiaoyun-ios-unsigned`（文件名 `xiaoyun-ios-unsigned.ipa`）

可在 Actions 页面手动触发，或推送 `ios_app/**` 后自动构建，在运行记录底部下载 artifact。

## TrollStore 安装步骤

1. 在电脑上下载 Actions artifact 或本地构建的 `xiaoyun-ios-unsigned.ipa`
2. 通过 AirDrop、文件 App、iCloud Drive 或局域网传到 iPhone
3. 在「文件」App 中点击 IPA → 分享 → 用 **TrollStore** 打开；或打开 TrollStore 点击右上角 `+` 选择该 IPA
4. 安装完成后桌面出现「小云助手」；首次启动按提示输入 HTTPS 服务器地址（如果构建时未预置）

注意事项：

- TrollStore 需要 iOS 版本在支持范围内；系统升级可能导致 TrollStore 失效，升级前先确认对应版本支持情况
- 这是未签名应用，不包含推送、Widget、App Clip 等需要签名/entitlement 的能力
- 重装或升级直接覆盖安装同一 Bundle ID 的 IPA 即可，登录 Cookie 一般会保留

## 目录结构

```
ios_app/
├── project.yml                 # XcodeGen 工程描述
├── Sources/
│   ├── AppDelegate.swift
│   ├── WebViewController.swift
│   └── Info.plist
└── Resources/
    └── Assets.xcassets/        # AppIcon 与启动背景色
```