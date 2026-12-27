package com.cloud.xyzs

import android.annotation.SuppressLint
import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.drawable.GradientDrawable
import android.net.Uri
import android.net.http.SslError
import android.os.Build
import android.os.Bundle
import android.os.Message
import android.os.SystemClock
import android.text.InputType
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputMethodManager
import android.webkit.CookieManager
import android.webkit.SslErrorHandler
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast

class MainActivity : Activity() {

    private lateinit var root: FrameLayout
    private lateinit var webContainer: FrameLayout
    private lateinit var webView: WebView
    private lateinit var progressBar: ProgressBar
    private lateinit var errorView: LinearLayout
    private lateinit var errorTitle: TextView
    private lateinit var errorDetail: TextView
    private lateinit var setupView: ScrollView
    private lateinit var setupInput: EditText
    private lateinit var setupError: TextView

    private var baseUrl: String? = null
    private var lastFailedUrl: String? = null
    private var lastBackPress = 0L

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        configureWindow()

        baseUrl = resolveBaseUrl()
        root = FrameLayout(this)
        setContentView(root)

        webView = createWebView()
        webContainer = FrameLayout(this)
        webContainer.addView(webView, FrameLayout.LayoutParams(MATCH, MATCH))

        progressBar = ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal).apply {
            max = 100
            visibility = View.GONE
            progressTintList = ColorStateList.valueOf(PRIMARY)
            progressBackgroundTintList = ColorStateList.valueOf(Color.TRANSPARENT)
        }
        webContainer.addView(
            progressBar,
            FrameLayout.LayoutParams(MATCH, dp(3), Gravity.TOP)
        )

        root.addView(webContainer, FrameLayout.LayoutParams(MATCH, MATCH))

        errorView = buildErrorView()
        root.addView(errorView, FrameLayout.LayoutParams(MATCH, MATCH))

        setupView = buildSetupView()
        root.addView(setupView, FrameLayout.LayoutParams(MATCH, MATCH))

        val initial = baseUrl
        if (initial != null) {
            showWeb()
            loadHome()
        } else {
            showSetup(null)
        }
    }

    @Suppress("DEPRECATION")
    private fun configureWindow() {
        window.statusBarColor = PRIMARY
        window.navigationBarColor = BG
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            window.decorView.systemUiVisibility = window.decorView.systemUiVisibility or
                View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR
        }
    }

    private fun resolveBaseUrl(): String? {
        val prefs = getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        val saved = normalizeBaseUrl(prefs.getString(KEY_BASE_URL, null) ?: "")
        if (saved != null) return saved
        val preset = normalizeBaseUrl(BuildConfig.APP_BASE_URL)
        if (preset != null) {
            prefs.edit().putString(KEY_BASE_URL, preset).apply()
            return preset
        }
        return null
    }

    private fun normalizeBaseUrl(raw: String?): String? {
        val value = raw?.trim()?.trimEnd('/') ?: return null
        if (value.isEmpty()) return null
        return try {
            val uri = Uri.parse(value)
            if (uri.scheme?.lowercase() != "https" || uri.host.isNullOrBlank()) null else value
        } catch (_: Exception) {
            null
        }
    }

    @SuppressLint("SetJavaScriptEnabled")
    private fun createWebView(): WebView {
        val view = WebView(this)
        view.setBackgroundColor(Color.WHITE)
        view.overScrollMode = View.OVER_SCROLL_NEVER

        with(view.settings) {
            javaScriptEnabled = true
            domStorageEnabled = true
            databaseEnabled = false
            allowFileAccess = false
            allowContentAccess = false
            mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
            setGeolocationEnabled(false)
            setSupportZoom(false)
            builtInZoomControls = false
            displayZoomControls = false
            setSupportMultipleWindows(true)
            javaScriptCanOpenWindowsAutomatically = false
            loadsImagesAutomatically = true
            cacheMode = WebSettings.LOAD_DEFAULT
            userAgentString = "$userAgentString XiaoYunAndroid/1.0.0"
        }

        CookieManager.getInstance().apply {
            setAcceptCookie(true)
            setAcceptThirdPartyCookies(view, false)
        }

        if (BuildConfig.DEBUG) {
            WebView.setWebContentsDebuggingEnabled(true)
        }

        view.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView?, request: WebResourceRequest?): Boolean {
                val uri = request?.url ?: return false
                return interceptUrl(uri)
            }

            override fun onPageFinished(view: WebView?, url: String?) {
                progressBar.visibility = View.GONE
            }

            override fun onReceivedError(
                view: WebView?,
                request: WebResourceRequest?,
                error: WebResourceError?
            ) {
                if (request?.isForMainFrame == true) {
                    showError(
                        title = "页面暂时打不开",
                        detail = friendlyErrorMessage(error),
                        failedUrl = request.url?.toString()
                    )
                }
            }

            override fun onReceivedHttpError(
                view: WebView?,
                request: WebResourceRequest?,
                errorResponse: WebResourceResponse?
            ) {
                val status = errorResponse?.statusCode ?: return
                if (request?.isForMainFrame == true && status >= 500) {
                    showError(
                        title = "服务器返回错误",
                        detail = "服务暂时不可用（HTTP $status），请稍后重试。",
                        failedUrl = request.url?.toString()
                    )
                }
            }

            override fun onReceivedSslError(
                view: WebView?,
                handler: SslErrorHandler?,
                error: SslError?
            ) {
                handler?.cancel()
                showError(
                    title = "安全连接失败",
                    detail = "服务器证书校验未通过，已停止加载。",
                    failedUrl = null
                )
            }
        }

        view.webChromeClient = object : WebChromeClient() {
            override fun onProgressChanged(view: WebView?, newProgress: Int) {
                if (newProgress >= 100) {
                    progressBar.visibility = View.GONE
                } else {
                    progressBar.visibility = View.VISIBLE
                    progressBar.progress = newProgress
                }
            }

            override fun onCreateWindow(
                view: WebView?,
                isDialog: Boolean,
                isUserGesture: Boolean,
                resultMsg: Message?
            ): Boolean {
                if (resultMsg == null) return false
                val transport = resultMsg.obj as? WebView.WebViewTransport ?: return false
                val temp = WebView(this@MainActivity)
                temp.webViewClient = object : WebViewClient() {
                    override fun shouldOverrideUrlLoading(v: WebView?, request: WebResourceRequest?): Boolean {
                        val uri = request?.url ?: return true
                        if (!interceptUrl(uri)) {
                            webView.loadUrl(uri.toString())
                        }
                        v?.destroy()
                        return true
                    }
                }
                transport.webView = temp
                resultMsg.sendToTarget()
                return true
            }
        }

        return view
    }

    private fun friendlyErrorMessage(error: WebResourceError?): String {
        return when (error?.errorCode) {
            WebViewClient.ERROR_HOST_LOOKUP -> "无法解析服务器地址，请检查网络或服务器地址。"
            WebViewClient.ERROR_CONNECT -> "无法连接服务器，请稍后重试。"
            WebViewClient.ERROR_TIMEOUT -> "连接超时，请稍后重试。"
            WebViewClient.ERROR_FAILED_SSL_HANDSHAKE -> "安全连接失败，请检查网络后重试。"
            WebViewClient.ERROR_REDIRECT_LOOP -> "页面重定向次数过多，请稍后重试。"
            else -> error?.description?.toString()?.takeIf { it.isNotBlank() }
                ?: "网络连接失败，请检查网络后重试。"
        }
    }

    private fun interceptUrl(uri: Uri): Boolean {
        val scheme = uri.scheme?.lowercase()
        if (scheme != "http" && scheme != "https") {
            try {
                startActivity(Intent(Intent.ACTION_VIEW, uri))
            } catch (_: ActivityNotFoundException) {
                // Ignore unsupported custom schemes.
            }
            return true
        }
        if (scheme != "https") {
            Toast.makeText(this, "仅支持安全连接（HTTPS）", Toast.LENGTH_SHORT).show()
            return true
        }
        val base = baseUrl ?: return true
        val baseHost = Uri.parse(base).host?.lowercase()
        val host = uri.host?.lowercase()
        if (host == null || host != baseHost) {
            openExternal(uri)
            return true
        }
        if (uri.path?.startsWith("/wx/oauth") == true) {
            Toast.makeText(this, "请在微信中打开公众号绑定", Toast.LENGTH_LONG).show()
            return true
        }
        return false
    }

    private fun openExternal(uri: Uri) {
        try {
            startActivity(Intent(Intent.ACTION_VIEW, uri))
        } catch (_: ActivityNotFoundException) {
            Toast.makeText(this, "无法打开外部链接", Toast.LENGTH_SHORT).show()
        }
    }

    private fun buildErrorView(): LinearLayout {
        return LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER
            setBackgroundColor(Color.WHITE)
            setPadding(dp(32), dp(32), dp(32), dp(32))
            visibility = View.GONE

            errorTitle = TextView(context).apply {
                text = "页面暂时打不开"
                textSize = 21f
                setTextColor(TEXT_PRIMARY)
                gravity = Gravity.CENTER
                setTypeface(typeface, android.graphics.Typeface.BOLD)
            }
            addView(errorTitle, LinearLayout.LayoutParams(MATCH, WRAP))

            errorDetail = TextView(context).apply {
                textSize = 14.5f
                setTextColor(TEXT_SECONDARY)
                gravity = Gravity.CENTER
                setLineSpacing(0f, 1.25f)
            }
            addView(
                errorDetail,
                LinearLayout.LayoutParams(MATCH, WRAP).apply { topMargin = dp(10) }
            )

            addView(
                makeButton("重试", primary = true).apply {
                    setOnClickListener {
                        val failed = lastFailedUrl
                        showWeb()
                        if (!failed.isNullOrBlank() && isInternalHttps(failed)) {
                            webView.loadUrl(failed)
                        } else {
                            loadHome()
                        }
                    }
                },
                LinearLayout.LayoutParams(MATCH, dp(50)).apply { topMargin = dp(24) }
            )

            addView(
                makeButton("更换服务器地址", primary = false).apply {
                    setOnClickListener { showSetup(null) }
                },
                LinearLayout.LayoutParams(MATCH, dp(50)).apply { topMargin = dp(12) }
            )
        }
    }

    private fun isInternalHttps(url: String): Boolean {
        val base = baseUrl ?: return false
        val uri = Uri.parse(url)
        return uri.scheme?.lowercase() == "https" &&
            uri.host?.lowercase() == Uri.parse(base).host?.lowercase()
    }

    private fun buildSetupView(): ScrollView {
        val scroll = ScrollView(this).apply {
            setBackgroundColor(Color.WHITE)
            isFillViewport = true
            visibility = View.GONE
        }
        val content = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(dp(28), dp(32), dp(28), dp(32))
        }

        val title = TextView(this).apply {
            text = "小云助手"
            textSize = 28f
            setTextColor(TEXT_PRIMARY)
            setTypeface(typeface, android.graphics.Typeface.BOLD)
        }
        content.addView(title, LinearLayout.LayoutParams(MATCH, WRAP))

        val subtitle = TextView(this).apply {
            text = "请输入小云助手服务器地址（仅支持 HTTPS）。保存后应用会记住该地址。"
            textSize = 14.5f
            setTextColor(TEXT_SECONDARY)
            setLineSpacing(0f, 1.25f)
        }
        content.addView(
            subtitle,
            LinearLayout.LayoutParams(MATCH, WRAP).apply { topMargin = dp(10) }
        )

        setupInput = EditText(this).apply {
            hint = "https://example.com"
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_URI
            imeOptions = EditorInfo.IME_ACTION_DONE
            isSingleLine = true
            textSize = 16f
            setTextColor(TEXT_PRIMARY)
            setHintTextColor(Color.parseColor("#9AA1AE"))
            background = GradientDrawable().apply {
                setColor(Color.WHITE)
                setStroke(dp(1), Color.parseColor("#DDE1EA"))
                cornerRadius = dp(14).toFloat()
            }
            setPadding(dp(16), dp(14), dp(16), dp(14))
            setOnEditorActionListener { _, actionId, _ ->
                if (actionId == EditorInfo.IME_ACTION_DONE) {
                    saveBaseUrl()
                    true
                } else {
                    false
                }
            }
        }
        content.addView(
            setupInput,
            LinearLayout.LayoutParams(MATCH, WRAP).apply { topMargin = dp(22) }
        )

        setupError = TextView(this).apply {
            textSize = 13.5f
            setTextColor(Color.parseColor("#DC2626"))
            visibility = View.GONE
        }
        content.addView(
            setupError,
            LinearLayout.LayoutParams(MATCH, WRAP).apply { topMargin = dp(8) }
        )

        content.addView(
            makeButton("保存并进入", primary = true).apply {
                setOnClickListener { saveBaseUrl() }
            },
            LinearLayout.LayoutParams(MATCH, dp(50)).apply { topMargin = dp(18) }
        )

        scroll.addView(content, FrameLayout.LayoutParams(MATCH, WRAP))
        return scroll
    }

    private fun saveBaseUrl() {
        val normalized = normalizeBaseUrl(setupInput.text?.toString())
        if (normalized == null) {
            setupError.text = "请输入以 https:// 开头的有效地址"
            setupError.visibility = View.VISIBLE
            return
        }
        setupError.visibility = View.GONE
        getSharedPreferences(PREFS, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_BASE_URL, normalized)
            .apply()
        baseUrl = normalized
        hideKeyboard()
        showWeb()
        loadHome()
    }

    private fun hideKeyboard() {
        val imm = getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
        imm?.hideSoftInputFromWindow(setupInput.windowToken, 0)
    }

    private fun showWeb() {
        setupView.visibility = View.GONE
        errorView.visibility = View.GONE
        webContainer.visibility = View.VISIBLE
    }

    private fun showSetup(message: String?) {
        webContainer.visibility = View.GONE
        errorView.visibility = View.GONE
        setupView.visibility = View.VISIBLE
        val current = baseUrl
        if (current != null) {
            setupInput.setText(current)
            setupInput.setSelection(current.length)
        } else {
            setupInput.setText(getSharedPreferences(PREFS, Context.MODE_PRIVATE).getString(KEY_BASE_URL, "") ?: "")
        }
        if (message != null) {
            setupError.text = message
            setupError.visibility = View.VISIBLE
        } else {
            setupError.visibility = View.GONE
        }
    }

    private fun loadHome() {
        val base = baseUrl ?: run {
            showSetup(null)
            return
        }
        lastFailedUrl = null
        errorView.visibility = View.GONE
        webView.loadUrl("$base/")
    }

    private fun showError(title: String, detail: String, failedUrl: String?) {
        lastFailedUrl = failedUrl
        errorTitle.text = title
        errorDetail.text = detail
        progressBar.visibility = View.GONE
        errorView.visibility = View.VISIBLE
    }

    private fun makeButton(label: String, primary: Boolean): Button {
        return Button(this).apply {
            text = label
            isAllCaps = false
            textSize = 16f
            setTypeface(typeface, android.graphics.Typeface.BOLD)
            setTextColor(if (primary) Color.WHITE else PRIMARY)
            background = GradientDrawable().apply {
                setColor(if (primary) PRIMARY else Color.parseColor("#EEF0F7"))
                cornerRadius = dp(14).toFloat()
            }
            stateListAnimator = null
            minHeight = 0
            minWidth = 0
            setPadding(dp(16), 0, dp(16), 0)
        }
    }

    private fun dp(value: Int): Int = (value * resources.displayMetrics.density + 0.5f).toInt()

    @Deprecated("Deprecated in Java")
    override fun onBackPressed() {
        if (setupView.visibility == View.VISIBLE) {
            super.onBackPressed()
            return
        }
        if (errorView.visibility == View.VISIBLE) {
            if (!lastFailedUrl.isNullOrBlank()) {
                val failed = lastFailedUrl
                showWeb()
                if (!failed.isNullOrBlank() && isInternalHttps(failed)) webView.loadUrl(failed) else loadHome()
                return
            }
            super.onBackPressed()
            return
        }
        if (webView.canGoBack()) {
            webView.goBack()
            return
        }
        val now = SystemClock.elapsedRealtime()
        if (now - lastBackPress < 2000) {
            super.onBackPressed()
            return
        }
        lastBackPress = now
        Toast.makeText(this, "再按一次退出", Toast.LENGTH_SHORT).show()
    }

    override fun onPause() {
        super.onPause()
        webView.onPause()
        CookieManager.getInstance().flush()
    }

    override fun onResume() {
        super.onResume()
        webView.onResume()
    }

    override fun onDestroy() {
        CookieManager.getInstance().flush()
        webView.destroy()
        super.onDestroy()
    }

    companion object {
        private const val MATCH = ViewGroup.LayoutParams.MATCH_PARENT
        private const val WRAP = ViewGroup.LayoutParams.WRAP_CONTENT
        private const val PREFS = "xiao_yun_prefs"
        private const val KEY_BASE_URL = "base_url"
        private val PRIMARY = Color.parseColor("#4F46E5")
        private val BG = Color.parseColor("#F4F6FB")
        private val TEXT_PRIMARY = Color.parseColor("#161B26")
        private val TEXT_SECONDARY = Color.parseColor("#6B7280")
    }
}