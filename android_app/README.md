# 小云助手 Android 壳应用

把线上 H5 封装成轻量原生 WebView 应用，包名固定为 `com.cloud.xyzs`，应用显示名为「小云助手」。

- **技术栈**：Kotlin + 系统 `WebView`，不引入 AndroidX / Capacitor / TWA
- **体积**：约 1 MB（Debug APK 实测约 0.8 MB）
- **系统要求**：Android 7.0+（minSdk 24），targetSdk 34
- **权限**：仅申请 `INTERNET`

## 功能

- 加载线上 H5，后端更新后不需要重新发版
- 登录态 Cookie 持久化
- 顶部加载进度条
- 断网 / 服务器错误 / HTTPS 证书错误时显示原生错误页，支持重试和更换服务器地址
- 返回键：优先网页历史后退；在首页连续按两次退出应用
- 站外链接交给系统浏览器打开
- 拦截 `/wx/oauth` 公众号授权路径，提示在微信中打开公众号完成绑定
- 仅允许 HTTPS，禁用明文 HTTP、文件访问和混合内容，不开放地理位置
- 首次启动未配置服务器地址时显示原生设置页，保存后记住地址

## 服务器地址配置（不要把真实域名提交到公开仓库）

服务器地址在构建时通过 `APP_BASE_URL` 注入，优先级如下：

1. Gradle 参数 `-PAPP_BASE_URL=https://your-domain.example`
2. 环境变量 `APP_BASE_URL`
3. 未跟踪的 `android_app/local.properties` 中的 `APP_BASE_URL=...`

如果都没有配置，App 首次启动会显示设置页，由用户手动输入 HTTPS 地址。

## 本地构建

需要 JDK 17+（本机 JDK 21 亦可）与 Android SDK（设置 `ANDROID_HOME` 或 `ANDROID_SDK_ROOT`）。

```powershell
cd android_app

# 不预置地址，首次启动由用户输入
.\gradlew.bat assembleDebug

# 或构建时写入线上地址（仅本地产物，不会提交到仓库）
.\gradlew.bat assembleDebug -PAPP_BASE_URL=https://your-domain.example
```

产物路径：`android_app/app/build/outputs/apk/debug/app-debug.apk`。

Linux / macOS 下把 `.\gradlew.bat` 换成 `./gradlew`。

## GitHub Actions

`.github/workflows/android.yml` 支持手动触发（`workflow_dispatch`），可选填写 `base_url` 参数；不填则打进空地址，首次启动手动输入。

> 公开仓库的 Actions 手动输入会出现在运行记录里，**不要**在公开仓库的 `base_url` 输入框填写真实域名。需要预置地址时使用本地构建，或在仓库 Secrets 之外自行保管产物。

## 签名与升级说明

- 本地构建的 Debug APK 使用当前账户的 Android 调试密钥签名，同一台机器后续重新构建可以直接覆盖安装。
- GitHub Actions 每次运行使用临时调试密钥，重新下载的 APK 若与旧版签名不一致，覆盖安装会失败，需要先卸载旧版再安装。
- 如需长期固定签名，可在本地生成一个自用 keystore 并自行签名，keystore 不要提交到仓库。

## 目录结构

```
android_app/
├── settings.gradle.kts
├── build.gradle.kts
├── gradle.properties
├── gradlew / gradlew.bat
├── gradle/wrapper/
└── app/
    ├── build.gradle.kts
    └── src/main/
        ├── AndroidManifest.xml
        ├── java/com/cloud/xyzs/MainActivity.kt
        └── res/
```