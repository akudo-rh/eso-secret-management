# oci-wi-broker 仕様書

`tools/oci-wi-broker` の仕様。設計の経緯と検証結果は [oci-wi-broker.md](oci-wi-broker.md)、構築・片付けは [oci-wi-broker-rebuild.md](oci-wi-broker-rebuild.md) を参照。

| 項目 | 内容 |
|---|---|
| 対象バージョン | `main` の `tools/oci-wi-broker`(2026-12-16 時点) |
| 状態 | 検証用。クラスタで動作確認済み(2026-12-15)。本番での利用は未決定([oci-apikey-hardening.md](oci-apikey-hardening.md) 1 章) |
| 規模 | Go 約 500 行(空行・コメントを除く)。テスト約 460 行 |
| 依存 | OCI Go SDK v65.119.0 のみ(他は Go の標準ライブラリ) |

## 1. 目的

**OpenShift 上の ESO(External Secrets Operator)から、API キーを使わずに、OCI Vault のシークレットを Namespace ごとの権限で読めるようにする。**

| 課題 | 内容 |
|---|---|
| ESO が対応していない | ESO の oracle プロバイダーの Workload Identity(`principalType: Workload`)は OKE 専用。OKE のノードにしかない専用の窓口(`:12250/resourcePrincipalSessionTokens`)を呼ぶため、OpenShift では動かない |
| OCI 側は対応している | OCI は 2026 年 9 月に、OKE 以外の Kubernetes 向けの Workload Identity(アイデンティティ・ドメインでのトークン交換)を公開した。OpenShift でも成立することを検証済み |

ブローカーは、この 2 つのあいだを埋める。**ESO から見ると「Webhook で呼べるシークレットの保管庫」、OCI から見ると「Kubernetes の ServiceAccount としてトークンを交換するアプリ」**として振る舞う。

### 1.1 やること・やらないこと

| やること | やらないこと |
|---|---|
| 指定された Namespace の ServiceAccount の ID で OCI に認証する | 独自の認証方式や暗号処理(すべて Kubernetes と OCI SDK の標準の仕組みを使う) |
| OCI Vault から、シークレットの現在のバージョンを名前で読む | 書き込み(ESO の PushSecret)、バージョンの指定、一覧の取得 |
| 読める範囲の判断を OCI の IAM ポリシーに任せる | 独自の権限管理(Namespace の許可・拒否の正規表現を除く) |
| 交換した OCI のトークンをメモリに保持して再利用する | シークレットの値の保持(毎回 OCI Vault から読む) |

## 2. 全体構成

```
[アプリの Namespace: app-a]
  ExternalSecret(remoteRef.key = db-password)
        │
[external-secrets]                           [oci-wi-broker]
  ESO コントローラー ── HTTPS GET ──────────▶ ブローカー
    ClusterSecretStore(webhook)               │ ① TokenRequest ─────────▶ Kubernetes API
    /v1/secrets?namespace=app-a&name=...      │    (app-a の default SA のトークン)
    Authorization: Bearer <共有トークン>       │ ② トークン交換 ─────────▶ OCI アイデンティティ・ドメイン
                                              │    (SA のトークン → RPST)     (Identity Propagation Trust)
                                              │ ③ GetSecretBundleByName ─▶ OCI Vault
                                              │    (RPST で署名)                (IAM ポリシーで判定)
        ◀──────── {"value": "..."} ───────────┘
```

### 2.1 処理の流れ

| # | 処理 | 主体 | 内容 |
|---|---|---|---|
| 0 | 要求 | ESO | ClusterSecretStore の URL テンプレート `{{ .remoteRef.namespace }}` に ExternalSecret の Namespace が入る。値は ESO が設定するので、アプリ側では偽れない |
| 1 | 受付 | ブローカー | 共有トークン、HTTP メソッド、Namespace 名・シークレット名の形式、Namespace の許可・拒否を確認する |
| 2 | SA のトークン | ブローカー → Kubernetes | 自分の SA のトークンで TokenRequest API を呼び、`app-a` の `default` SA のトークン(有効 600 秒)を作る |
| 3 | トークン交換 | OCI SDK → ドメイン | SA のトークンと、SDK が作った一時的な公開鍵を送り、RPST(有効 1200 秒)を受け取る。OAuth クライアントの ID とシークレットで認証する |
| 4 | 読み取り | OCI SDK → Vault | RPST と一時的な秘密鍵で要求に署名し、シークレットを名前で読む。OCI は RPST に入った SA 名などを IAM ポリシーの条件と照合する |
| 5 | 応答 | ブローカー → ESO | 値(Base64 を復号した文字列)を JSON で返す。ESO は `$.value` を取り出して Secret にする |

2 回目以降は、RPST の期限が切れるまで 2〜3 を省略する(SDK の機能)。検証では、初回 559 ms、2 回目 20 ms だった。

## 3. 要素技術

| 分類 | 技術 | 使い方 | 参照 |
|---|---|---|---|
| Kubernetes | **ServiceAccount のトークン(JWT)** | OIDC 形式の署名付きトークン。`iss`(発行者)、`sub`(`system:serviceaccount:<ns>:<sa>`)、`aud`、`exp` を持ち、RS256 で署名される。ヘッダーの `kid` で署名鍵を示す | Kubernetes の ServiceAccount token volume projection |
| | **TokenRequest API** | `POST /api/v1/namespaces/<ns>/serviceaccounts/<sa>/token`。ブローカーは他の Namespace の SA のトークンを作る。RBAC で `serviceaccounts/token` の `create` を `resourceNames: ["default"]` に限定 | `authentication.k8s.io/v1` |
| | **OIDC ディスカバリーと JWKS** | `/.well-known/openid-configuration`、`/openid/v1/jwks`。OpenShift は匿名アクセスを許可しないため、公開鍵は PEM で OCI に登録する | — |
| | RBAC、NetworkPolicy | ブローカーの権限、ESO からの通信だけを受け付ける | — |
| OCI | **アイデンティティ・ドメインの OAuth 2.0 トークン交換** | RFC 8693 のトークン交換。`grant_type=urn:ietf:params:oauth:grant-type:token-exchange`、`requested_token_type=urn:oci:token-type:oci-rpst`、`res_type=k8sworkload`、`subject_token_type=jwt`、`public_key`(DER の Base64)。呼び出し側は Client Credentials で認証 | RFC 8693、RFC 6749 |
| | **Identity Propagation Trust** | 「この発行者のトークンを、この公開鍵で検証し、この OAuth クライアントからの交換を受け付ける」という信頼設定。`subjectType: Resource`、`impersonatingResource: k8sworkload`、`claimPropagations: ["ext_iss"]` | Oracle のブログ(2026-09-24) |
| | **RPST(Resource Principal Session Token)** | 交換で受け取る OCI のトークン。主体の種類 `identityfederateddomainapp`、名前(SA 名)、ドメイン、発行者をクレームに持つ | — |
| | **所持証明(Proof of Possession)と HTTP 署名** | RPST だけでは使えない。交換時に送った公開鍵に対応する秘密鍵で、OCI API の要求に署名する(`keyId="ST$<RPST>"`)。RPST が盗まれても、秘密鍵がなければ使えない | OCI の要求署名(draft-cavage-http-signatures) |
| | **IAM ポリシーの条件** | `request.principal.type`、`request.principal.name`、`request.principal.domain.id`、`request.principal.ext_iss` で、どの SA がどのシークレットを読めるかを決める | — |
| | **OCI Vault(Secrets)API** | `GetSecretBundleByName`(Vault の OCID とシークレット名)。値は Base64 で返る | — |
| | **OCI Go SDK** | `auth.TokenExchangeConfigurationProviderFromIssuer`(交換、一時鍵の作成、RPST の再取得、署名)、`secrets.SecretsClient` | v65.119.0 |
| ESO | **Webhook プロバイダー** | URL・ヘッダーのテンプレート(`{{ .remoteRef.namespace }}`、`{{ .remoteRef.key }}`、`{{ .auth.token }}`)、`result.jsonPath`、`caProvider`、認証用 Secret のラベル `external-secrets.io/type: webhook` | 上流 ESO v0.20.0 以降(Red Hat 版 1.2.1 は 2.5.0 相当) |
| OpenShift | **service CA** | Service の注釈で TLS の証明書を自動発行し、ConfigMap の注釈で CA を配る。ESO はこの CA でブローカーを検証する | — |
| | `ExternalSecretsConfig` | Red Hat 版 ESO の設定。ESO からブローカーへの通信許可(NetworkPolicy)を Operator 経由で追加する | — |
| | BuildConfig(Binary、Docker)、ImageStream | クラスタ内でイメージをビルドする | — |
| 実装 | Go の標準ライブラリ | `net/http`(HTTPS サーバー、TokenRequest の呼び出し)、`crypto/subtle`(定数時間の比較)、`log/slog`(JSON のログ)、`regexp` | Go 1.24.5 以上 |
| | UBI 9 | `ubi9/go-toolset` でビルド、`ubi9/ubi-minimal` で実行 | — |

## 4. インターフェース

### 4.1 `GET /v1/secrets`

| 項目 | 内容 |
|---|---|
| クエリ | `namespace`(ExternalSecret の Namespace)、`name`(OCI Vault のシークレット名) |
| 認証 | `Authorization: Bearer <共有トークン>`(`AUTH_TOKEN_FILE` の値と定数時間で比較) |
| 成功時 | `200`、`{"value": "<シークレットの値>"}`、`Cache-Control: no-store` |

| ステータス | 条件 | 本文 |
|---|---|---|
| 200 | 読めた | `{"value": "..."}` |
| 400 | `namespace` が DNS ラベルの形式でない、`name` が `^[A-Za-z0-9._-]{1,255}$` でない | `{"error": "invalid namespace"}` など |
| 401 | 共有トークンがない・一致しない | `{"error": "unauthorized"}` |
| 403 | Namespace が許可の正規表現に合わない、または拒否の正規表現に合う | `{"error": "namespace not allowed"}` |
| 404 | OCI が 404 を返した(存在しない、または IAM ポリシーで許可されていない。OCI は両者を区別しない) | `{"error": "secret not found or not authorized"}` |
| 405 | GET 以外 | `{"error": "method not allowed"}` |
| 502 | OCI クライアントを作れない、トークン交換や Vault の呼び出しが失敗した | `{"error": "cannot read secret from OCI Vault"}` など |

ESO の Webhook プロバイダーは、404 を「シークレットがない」として扱う。

### 4.2 `GET /healthz`

常に `200 ok`。Deployment の readiness・liveness プローブで使う。

### 4.3 ログ

標準出力に JSON で出す。**シークレットの値、トークン、クライアント・シークレットは出さない。**

| メッセージ | 項目 |
|---|---|
| `starting oci-wi-broker` | 待ち受けアドレス、TLS の有無、リージョン、SA 名、Namespace の許可・拒否の正規表現 |
| `request`(1 要求ごと) | `namespace`、`name`、`status`、`durationMs`、`remote` |
| `cannot create OCI client` / `cannot read secret` | Namespace、シークレット名、エラー |

## 5. 設定

すべて環境変数で与える(Deployment が唯一の設定の置き場所)。

| 変数 | 必須 | 既定値 | 内容 |
|---|---|---|---|
| `OCI_DOMAIN_URL` | ✔ | — | アイデンティティ・ドメインの URL。`https://` で始まり、パスなし |
| `OCI_CLIENT_ID` / `OCI_CLIENT_SECRET` | ✔ | — | 信頼設定の `oauthClients` に登録した OAuth クライアント(Secret から注入) |
| `OCI_REGION` | ✔ | — | Vault のリージョン |
| `OCI_VAULT_ID` | ✔ | — | 読み取り先の Vault の OCID(1 つ) |
| `AUTH_TOKEN_FILE` | ✔ | — | ESO と共有するトークンのファイル。32 文字以上。前後の空白は除く |
| `OCI_RES_TYPE` | | `k8sworkload` | 信頼設定の `impersonatingResource` と一致させる |
| `SERVICE_ACCOUNT_NAME` | | `default` | 各 Namespace で使う SA 名。RBAC の `resourceNames` と合わせる |
| `SA_TOKEN_AUDIENCES` | | なし | SA のトークンの audience(カンマ区切り) |
| `SA_TOKEN_EXPIRATION_SECONDS` | | `600` | SA のトークンの有効期間(600 以上。Kubernetes の下限) |
| `NAMESPACE_ALLOW_REGEX` | | `^.*$` | 対象にする Namespace |
| `NAMESPACE_DENY_REGEX` | | `^(default\|openshift\|openshift-.*\|kube-.*)$` | 対象外にする Namespace(許可より優先) |
| `LISTEN_ADDR` | | `:8443` | 待ち受けアドレス |
| `TLS_CERT_FILE` / `TLS_KEY_FILE` | | なし | 両方を指定すると HTTPS。片方だけはエラー |

設定に誤りがあれば、起動時にエラーを出して終了する。

## 6. 内部設計

| ファイル | 役割 |
|---|---|
| `main.go` | 設定の読み込み、HTTP(S) サーバーの起動、SIGTERM での停止(最大 10 秒待つ) |
| `config.go` | 環境変数の読み込みと検証 |
| `broker.go` | HTTP の受付、入力の検証、共有トークンの照合、Namespace ごとの OCI クライアントの保持、応答 |
| `kubetoken.go` | TokenRequest API の呼び出し。client-go は使わず、Pod 内の CA と自分の SA のトークン(呼ぶたびに読み直す)で HTTPS を直接呼ぶ |
| `oci.go` | OCI SDK の設定(トークン交換、SecretsClient)、シークレットの読み取りとエラーの変換 |

**Namespace ごとの OCI クライアント**: 初めての Namespace で作成し、以降は再利用する(排他制御あり)。作成に失敗した場合は保持しない。RPST の再取得と一時鍵の管理は SDK が行う。

**トークンの有効期間**

| トークン | 有効期間 | 更新 |
|---|---|---|
| ブローカー自身の SA のトークン | kubelet が管理 | ファイルを毎回読み直す |
| 各 Namespace の SA のトークン | 600 秒 | 交換のたびに新しく作る |
| RPST | 1200 秒(OCI が決める) | SDK が期限前に交換し直す |

**タイムアウト**: ヘッダーの読み込み 10 秒、要求の読み込み 30 秒、応答の書き込み 60 秒、待機 120 秒、TokenRequest 15 秒。

## 7. セキュリティ

| 観点 | 対策 |
|---|---|
| 呼び出し元の限定 | NetworkPolicy で `external-secrets` Namespace からの 8443 番だけを受け付ける。さらに共有トークンで ESO を認証する |
| 通信の暗号化 | service CA の証明書で HTTPS。ESO は CA を検証する |
| Namespace のなりすまし | Namespace は ESO が URL に入れる。アプリ側は ExternalSecret で指定できない |
| 権限の範囲 | Kubernetes: `default` SA のトークンだけ作れる。OCI: IAM ポリシーに書いた SA だけが、書いたシークレットだけを読める。`default`、`openshift-*`、`kube-*` は既定で拒否 |
| 入力の検証 | Namespace 名とシークレット名の形式を確認してから処理する |
| 値の取り扱い | 値はログに出さず、メモリにも保持しない。応答に `Cache-Control: no-store` |
| 秘密情報 | OAuth クライアントのシークレットと共有トークンは Secret から注入。コードやイメージには入れない |
| コンテナ | 非 root、ルートファイルシステムは読み取り専用、権限昇格なし、capabilities をすべて削除、seccomp は RuntimeDefault(restricted SCC で動く) |

**残るリスク**

| リスク | 内容 |
|---|---|
| ブローカー自体の侵害 | ブローカーはどの Namespace の `default` SA にもなれる。侵害されると、IAM ポリシーで許可されたシークレットをすべて読まれる |
| 共有トークンの漏えい | `external-secrets` Namespace から到達できる Pod であれば、任意の Namespace を指定して読める。NetworkPolicy で到達元を ESO の Namespace に限定している |
| OAuth クライアントのシークレット | 長期間有効。単独では Vault を読めない(有効な SA のトークンも必要)が、管理と入れ替えは必要 |

## 8. 制約

| 制約 | 内容 |
|---|---|
| 読み取りだけ | ESO の PushSecret(書き込み)には対応しない |
| 現在のバージョンだけ | `remoteRef.version` は使わない |
| 文字列だけ | 値を文字列として JSON で返す。バイナリーのシークレットは正しく返せない |
| Vault は 1 つ | `OCI_VAULT_ID` で 1 つに固定。複数の Vault を使うには、ブローカーを複数置く |
| 1 レプリカ | 冗長化と負荷分散は未検討。ブローカーが止まると新しい同期は失敗する(作成済みの Secret は残る) |
| 署名鍵は 1 つ | 信頼設定に登録するクラスタの署名鍵は 1 つ。鍵が変わったら作り直す |
| 1 ドメインに 1 クラスタ | OpenShift の発行者は全クラスタで同じなので、同じドメインに複数クラスタを登録すると区別できない |
| メトリクスなし | Prometheus のメトリクスは出さない(ログのみ) |

## 9. ビルドと依存

| 項目 | 内容 |
|---|---|
| Go | 1.24.5 以上(`go.mod`) |
| 直接の依存 | `github.com/oracle/oci-go-sdk/v65` v65.119.0。v65.129.0 以降は Go 1.26 が必要 |
| 間接の依存 | `gofrs/flock`、`sony/gobreaker/v2`、`youmark/pkcs8`、`golang.org/x/crypto`、`golang.org/x/sys`(いずれも SDK が使う) |
| イメージ | `registry.access.redhat.com/ubi9/go-toolset`(ビルド)、`ubi9/ubi-minimal`(実行)。CGO なし、静的リンク |
| ビルド | `oc start-build oci-wi-broker --from-dir=tools/oci-wi-broker`(BuildConfig)、または `podman build` |

## 10. テスト

`go vet ./...`、`go test -race ./...`。クラスタと OCI には接続せず、偽のサーバーで確認する。

| テスト | 確認すること |
|---|---|
| `TestHandleGetSecret` | ステータスコードの判定(認証、入力の形式、Namespace の許可・拒否、404、502)、`Cache-Control` |
| `TestFetcherIsCachedPerNamespace` / `TestFactoryErrorIsNotCached` | OCI クライアントを Namespace ごとに再利用し、失敗は保持しない |
| `TestHealthz` | ヘルスチェック |
| `TestLoadConfigDefaults` / `TestLoadConfigErrors` / `TestDefaultNamespaceRules` | 設定の既定値、誤りの検出、既定の拒否対象 |
| `TestTokenMinter` | TokenRequest の URL・本文・認証ヘッダー |
| `TestTokenExchangeRequest` | 交換の要求が、検証で curl で成功したものと同じ形式になる(各項目、Basic 認証、`public_key` が DER の RSA 公開鍵)。RPST を再利用する(交換は 1 回) |
| `TestOCIFetcher` | `ST$` で始まる keyId での署名、値の復号、404 の変換 |

## 11. 保守で必要な作業

| 作業 | 頻度・きっかけ |
|---|---|
| Go、OCI SDK、UBI イメージの更新と再ビルド | 脆弱性の公表時、定期的に |
| OAuth クライアントのシークレットの入れ替え | 定期的に(Secret を更新して再起動) |
| 共有トークンの入れ替え | 定期的に(Secret を更新して再起動) |
| 信頼設定の作り直し | クラスタの SA の署名鍵が変わったとき |
| ESO の更新時の確認 | Webhook プロバイダーの仕様(テンプレート、ラベル、接続確認)が変わっていないか |
| OCI の仕様変更の確認 | トークン交換、RPST、IAM ポリシーの条件 |
