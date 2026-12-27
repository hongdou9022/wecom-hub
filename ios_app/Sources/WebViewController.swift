import UIKit
import WebKit

final class WebViewController: UIViewController, WKNavigationDelegate, WKUIDelegate {

    private let brand = UIColor(hex: 0x4F46E5)
    private let pageBackground = UIColor(hex: 0xF4F6FB)
    private let textPrimary = UIColor(hex: 0x161B26)
    private let textSecondary = UIColor(hex: 0x6B7280)
    private let prefsKey = "base_url"

    private var webView: WKWebView!
    private var progressView: UIProgressView!
    private var errorView: UIView!
    private var errorTitleLabel: UILabel!
    private var errorDetailLabel: UILabel!
    private var retryButton: UIButton!
    private var changeServerButton: UIButton!
    private var progressObservation: NSKeyValueObservation?

    private var baseURL: String?
    private var lastFailedURL: URL?
    private var didPromptOnLaunch = false
    private var retryOpensSetup = false

    override func viewDidLoad() {
        super.viewDidLoad()
        view.backgroundColor = pageBackground
        configureWebView()
        configureErrorView()
        loadInitialURL()
    }

    override func viewDidAppear(_ animated: Bool) {
        super.viewDidAppear(animated)
        if baseURL == nil && !didPromptOnLaunch {
            didPromptOnLaunch = true
            showServerPrompt()
        }
    }

    override var preferredStatusBarStyle: UIStatusBarStyle { .lightContent }

    // MARK: - UI

    private func configureWebView() {
        let topBackground = UIView()
        topBackground.backgroundColor = brand
        topBackground.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(topBackground)

        let config = WKWebViewConfiguration()
        config.preferences.javaScriptCanOpenWindowsAutomatically = true
        config.defaultWebpagePreferences.allowsContentJavaScript = true

        webView = WKWebView(frame: .zero, configuration: config)
        webView.translatesAutoresizingMaskIntoConstraints = false
        webView.navigationDelegate = self
        webView.uiDelegate = self
        webView.backgroundColor = .white
        webView.isOpaque = true
        webView.allowsBackForwardNavigationGestures = true
        webView.scrollView.contentInsetAdjustmentBehavior = .never
        webView.scrollView.showsVerticalScrollIndicator = false
        view.addSubview(webView)

        progressView = UIProgressView(progressViewStyle: .bar)
        progressView.translatesAutoresizingMaskIntoConstraints = false
        progressView.progressTintColor = brand
        progressView.trackTintColor = .clear
        progressView.isHidden = true
        view.addSubview(progressView)

        NSLayoutConstraint.activate([
            topBackground.topAnchor.constraint(equalTo: view.topAnchor),
            topBackground.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            topBackground.trailingAnchor.constraint(equalTo: view.trailingAnchor),
            topBackground.bottomAnchor.constraint(equalTo: view.safeAreaLayoutGuide.topAnchor),

            webView.topAnchor.constraint(equalTo: view.safeAreaLayoutGuide.topAnchor),
            webView.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            webView.trailingAnchor.constraint(equalTo: view.trailingAnchor),
            webView.bottomAnchor.constraint(equalTo: view.bottomAnchor),

            progressView.topAnchor.constraint(equalTo: view.safeAreaLayoutGuide.topAnchor),
            progressView.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            progressView.trailingAnchor.constraint(equalTo: view.trailingAnchor),
            progressView.heightAnchor.constraint(equalToConstant: 2)
        ])

        progressObservation = webView.observe(\.estimatedProgress, options: [.new]) { [weak self] webView, _ in
            let progress = Float(webView.estimatedProgress)
            self?.progressView.setProgress(progress, animated: true)
            self?.progressView.isHidden = progress >= 0.999
        }
    }

    private func configureErrorView() {
        errorView = UIView()
        errorView.backgroundColor = .white
        errorView.translatesAutoresizingMaskIntoConstraints = false
        errorView.isHidden = true
        view.addSubview(errorView)

        errorTitleLabel = UILabel()
        errorTitleLabel.font = .systemFont(ofSize: 21, weight: .bold)
        errorTitleLabel.textColor = textPrimary
        errorTitleLabel.textAlignment = .center
        errorTitleLabel.numberOfLines = 0

        errorDetailLabel = UILabel()
        errorDetailLabel.font = .systemFont(ofSize: 14.5)
        errorDetailLabel.textColor = textSecondary
        errorDetailLabel.textAlignment = .center
        errorDetailLabel.numberOfLines = 0

        retryButton = makeButton(title: "重试", filled: true)
        retryButton.addTarget(self, action: #selector(retryTapped), for: .touchUpInside)

        changeServerButton = makeButton(title: "更换服务器地址", filled: false)
        changeServerButton.addTarget(self, action: #selector(changeServerTapped), for: .touchUpInside)

        let stack = UIStackView(arrangedSubviews: [
            errorTitleLabel,
            errorDetailLabel,
            retryButton,
            changeServerButton
        ])
        stack.axis = .vertical
        stack.alignment = .fill
        stack.spacing = 12
        stack.setCustomSpacing(24, after: errorDetailLabel)
        stack.translatesAutoresizingMaskIntoConstraints = false
        errorView.addSubview(stack)

        NSLayoutConstraint.activate([
            errorView.topAnchor.constraint(equalTo: view.safeAreaLayoutGuide.topAnchor),
            errorView.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            errorView.trailingAnchor.constraint(equalTo: view.trailingAnchor),
            errorView.bottomAnchor.constraint(equalTo: view.bottomAnchor),

            stack.centerYAnchor.constraint(equalTo: errorView.centerYAnchor),
            stack.leadingAnchor.constraint(equalTo: errorView.leadingAnchor, constant: 32),
            stack.trailingAnchor.constraint(equalTo: errorView.trailingAnchor, constant: -32)
        ])
    }

    private func makeButton(title: String, filled: Bool) -> UIButton {
        let button = UIButton(type: .system)
        button.translatesAutoresizingMaskIntoConstraints = false
        button.setTitle(title, for: .normal)
        button.titleLabel?.font = .systemFont(ofSize: 16, weight: .semibold)
        button.setTitleColor(filled ? .white : brand, for: .normal)
        button.backgroundColor = filled ? brand : UIColor(hex: 0xEEF0F7)
        button.layer.cornerRadius = 14
        button.heightAnchor.constraint(equalToConstant: 50).isActive = true
        return button
    }

    // MARK: - Loading

    private func loadInitialURL() {
        if let saved = Self.normalizeBaseURL(UserDefaults.standard.string(forKey: prefsKey)) {
            baseURL = saved
            loadHome()
            return
        }
        if let preset = Self.normalizeBaseURL(Bundle.main.object(forInfoDictionaryKey: "AppBaseURL") as? String) {
            baseURL = preset
            loadHome()
            return
        }
        showError(
            title: "尚未设置服务器地址",
            detail: "请先填写小云助手服务器地址（仅支持 HTTPS）。",
            failedURL: nil,
            retryTitle: "设置服务器地址",
            showChangeServer: false,
            retryOpensSetup: true
        )
    }

    private func loadHome() {
        guard let base = baseURL, let url = URL(string: base + "/") else { return }
        lastFailedURL = nil
        errorView.isHidden = true
        webView.load(URLRequest(url: url))
    }

    private func showError(
        title: String,
        detail: String,
        failedURL: URL?,
        retryTitle: String = "重试",
        showChangeServer: Bool = true,
        retryOpensSetup: Bool = false
    ) {
        lastFailedURL = failedURL
        self.retryOpensSetup = retryOpensSetup || baseURL == nil
        errorTitleLabel.text = title
        errorDetailLabel.text = detail
        retryButton.setTitle(retryTitle, for: .normal)
        changeServerButton.isHidden = !showChangeServer
        progressView.isHidden = true
        errorView.isHidden = false
    }

    private func isInternal(_ url: URL) -> Bool {
        guard url.scheme?.lowercased() == "https",
              let base = baseURL,
              let baseHost = URL(string: base)?.host?.lowercased(),
              let host = url.host?.lowercased() else {
            return false
        }
        return host == baseHost
    }

    private static func normalizeBaseURL(_ raw: String?) -> String? {
        guard var value = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !value.isEmpty else {
            return nil
        }
        while value.hasSuffix("/") {
            value.removeLast()
        }
        guard let comps = URLComponents(string: value),
              comps.scheme?.lowercased() == "https",
              let host = comps.host,
              !host.isEmpty else {
            return nil
        }
        return value
    }

    private func friendlyMessage(for error: Error) -> String {
        let ns = error as NSError
        switch ns.code {
        case NSURLErrorNotConnectedToInternet:
            return "网络未连接，请检查网络后重试。"
        case NSURLErrorTimedOut:
            return "连接超时，请稍后重试。"
        case NSURLErrorCannotFindHost, NSURLErrorCannotConnectToHost:
            return "无法连接服务器，请检查网络或服务器地址。"
        default:
            return ns.localizedDescription
        }
    }

    private func showServerPrompt() {
        let alert = UIAlertController(
            title: "服务器地址",
            message: "请输入小云助手服务器地址（仅支持 HTTPS）",
            preferredStyle: .alert
        )
        alert.addTextField { [weak self] field in
            field.placeholder = "https://example.com"
            field.keyboardType = .URL
            field.autocapitalizationType = .none
            field.autocorrectionType = .no
            field.clearButtonMode = .whileEditing
            field.text = self?.baseURL ?? UserDefaults.standard.string(forKey: "base_url")
        }
        alert.addAction(UIAlertAction(title: "取消", style: .cancel) { [weak self] _ in
            guard let self = self, self.baseURL == nil else { return }
            let message = self.errorTitleLabel.text == "服务器地址无效"
                ? "服务器地址无效，请输入以 https:// 开头的有效地址。"
                : "尚未设置服务器地址，请点击下方按钮进行设置。"
            self.showError(
                title: "尚未设置服务器地址",
                detail: message,
                failedURL: nil,
                retryTitle: "设置服务器地址",
                showChangeServer: false
            )
        })
        alert.addAction(UIAlertAction(title: "保存", style: .default) { [weak self, weak alert] _ in
            let raw = alert?.textFields?.first?.text ?? ""
            guard let normalized = Self.normalizeBaseURL(raw) else {
                DispatchQueue.main.async {
                    self?.showError(
                        title: "服务器地址无效",
                        detail: "请输入以 https:// 开头的有效地址。",
                        failedURL: nil,
                        retryTitle: "重新设置",
                        showChangeServer: false,
                        retryOpensSetup: true
                    )
                }
                return
            }
            self?.saveBaseURL(normalized)
        })
        present(alert, animated: true)
    }

    private func saveBaseURL(_ normalized: String) {
        UserDefaults.standard.set(normalized, forKey: prefsKey)
        baseURL = normalized
        loadHome()
    }

    @objc private func retryTapped() {
        if retryOpensSetup || baseURL == nil {
            showServerPrompt()
            return
        }
        if let failed = lastFailedURL, isInternal(failed) {
            errorView.isHidden = true
            webView.load(URLRequest(url: failed))
        } else {
            loadHome()
        }
    }

    @objc private func changeServerTapped() {
        showServerPrompt()
    }

    private func showAlert(title: String, message: String) {
        let alert = UIAlertController(title: title, message: message, preferredStyle: .alert)
        alert.addAction(UIAlertAction(title: "知道了", style: .default))
        present(alert, animated: true)
    }

    // MARK: - WKNavigationDelegate

    func webView(
        _ webView: WKWebView,
        decidePolicyFor navigationAction: WKNavigationAction,
        decisionHandler: @escaping (WKNavigationActionPolicy) -> Void
    ) {
        guard let url = navigationAction.request.url else {
            decisionHandler(.cancel)
            return
        }
        let scheme = url.scheme?.lowercased() ?? ""
        if scheme != "http" && scheme != "https" {
            if UIApplication.shared.canOpenURL(url) {
                UIApplication.shared.open(url)
            }
            decisionHandler(.cancel)
            return
        }
        guard scheme == "https" else {
            decisionHandler(.cancel)
            return
        }
        guard isInternal(url) else {
            UIApplication.shared.open(url)
            decisionHandler(.cancel)
            return
        }
        if url.path.hasPrefix("/wx/oauth") {
            showAlert(
                title: "请在微信中打开",
                message: "公众号绑定需要在微信中完成：请从微信公众号菜单进入小云助手。"
            )
            decisionHandler(.cancel)
            return
        }
        decisionHandler(.allow)
    }

    func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation!) {
        errorView.isHidden = true
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        progressView.setProgress(0, animated: false)
        progressView.isHidden = true
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        handleLoadFailure(error)
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        handleLoadFailure(error)
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        if webView.url != nil {
            webView.reload()
        } else {
            loadHome()
        }
    }

    private func handleLoadFailure(_ error: Error) {
        let ns = error as NSError
        if ns.domain == NSURLErrorDomain && ns.code == NSURLErrorCancelled {
            return
        }
        showError(
            title: "页面暂时打不开",
            detail: friendlyMessage(for: error),
            failedURL: webView.url
        )
    }

    // MARK: - WKUIDelegate

    func webView(
        _ webView: WKWebView,
        createWebViewWith configuration: WKWebViewConfiguration,
        for navigationAction: WKNavigationAction,
        windowFeatures: WKWindowFeatures
    ) -> WKWebView? {
        guard let url = navigationAction.request.url else { return nil }
        if isInternal(url) {
            if url.path.hasPrefix("/wx/oauth") {
                showAlert(
                    title: "请在微信中打开",
                    message: "公众号绑定需要在微信中完成：请从微信公众号菜单进入小云助手。"
                )
            } else {
                webView.load(URLRequest(url: url))
            }
        } else if url.scheme?.lowercased() == "https" {
            UIApplication.shared.open(url)
        }
        return nil
    }
}

private extension UIColor {
    convenience init(hex: UInt32, alpha: CGFloat = 1) {
        let red = CGFloat((hex >> 16) & 0xFF) / 255.0
        let green = CGFloat((hex >> 8) & 0xFF) / 255.0
        let blue = CGFloat(hex & 0xFF) / 255.0
        self.init(red: red, green: green, blue: blue, alpha: alpha)
    }
}