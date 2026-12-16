# OCI Workload Identity: ESO の Webhook プロバイダーと自作ブローカーで使う

ESO の oracle プロバイダーの `principalType: Workload` は OKE 専用で、OpenShift では動かない([oci-workload-identity.md](oci-workload-identity.md) 8.2・8.8)。一方、OCI 側の Workload Identity(アイデンティティ・ドメインのトークン交換)は OpenShift で成立する(同 8.5)。

本書は、その間を埋める**自作のブローカー(`oci-wi-broker`)**を ESO の **Webhook プロバイダー**から呼ぶ構成をまとめる。ESO 本体は Red Hat 版のまま使う。

- 確度の凡例: **✔** ソース・テストで確認 / **△** 推定(要検証) / **？** 未確認
- 状態: **コード、マニフェスト、単体テストに加え、クラスタでの検証まで完了(2026-12-15)。`wi-test` で同期に成功し、ポリシーのない `wi-test-b` では 404 で拒否された(5.1)**

## 1. 構成

```
アプリの Namespace(app-a, app-b, ...)
  └ ExternalSecret ─(共通の ClusterSecretStore: webhook)─┐
                                                          ▼
ESO コントローラー ── GET /v1/secrets?namespace=app-a&name=<シークレット名> ──> oci-wi-broker(クラスタに 1 つ)
                                                                                ① app-a の default SA のトークンを作る(TokenRequest)
                                                                                ② アイデンティティ・ドメインで RPST に交換
                                                                                ③ RPST で OCI Vault から読み取り → {"value": "..."}
                                                          OCI IAM ポリシー: 「app-a の SA は app-a-* だけ」
```

| # | 処理 | 説明 |
|---|---|---|
| ① | Namespace の特定 | ESO の Webhook プロバイダーは、URL のテンプレートで `{{ .remoteRef.namespace }}`(ExternalSecret の Namespace)を使える ✔(上流 ESO v0.20.0 以降。`providers/v1/webhook/pkg/webhook/webhook.go` の `GetTemplateData()`)。値は ESO が設定するため、アプリ側では偽れない |
| ② | SA のトークン | ブローカーが、その Namespace の `default` SA のトークンを TokenRequest で作る(有効期間 600 秒)。RBAC は `serviceaccounts/token` の `create` を `resourceNames: ["default"]` に限定 |
| ③ | トークン交換 | OCI SDK の `auth.TokenExchangeConfigurationProviderFromIssuer`(RPST、`res_type=k8sworkload`、OAuth クライアント資格情報)。検証で curl で成功した交換と同じリクエストになることをテストで確認 ✔ |
| ④ | Vault の読み取り | `GetSecretBundleByName`(ブローカーに設定した Vault 内のシークレット名で取得)。OCI の 404(存在しない、または権限がない)は 404 で返す |
| ⑤ | キャッシュ | Namespace ごとに RPST を保持し、期限(20 分)が切れたら交換し直す(SDK の機能) |

**Namespace を増やすときの作業**

| 作業 | 要否 |
|---|---|
| SA の作成 | 不要(各 Namespace に最初からある `default` を使う) |
| SecretStore の作成 | 不要(共通の ClusterSecretStore を使う) |
| ブローカーの追加 | 不要 |
| **OCI のポリシーに 1 行追加** | **必要**(`request.principal.name = 'system:serviceaccount:<ns>:default'` と、読めるシークレットの条件)。Terraform などで自動化する |
| ExternalSecret の作成 | 必要(アプリ側の通常の作業) |

## 2. セキュリティ上の考慮

| 観点 | 対策 |
|---|---|
| ブローカーはシークレットを返す窓口になる | NetworkPolicy で、`external-secrets` Namespace からの 8443 番だけを許可。さらに共有トークン(Bearer、32 文字以上、定数時間で比較)で ESO を認証 |
| 通信の暗号化 | OpenShift の service CA の証明書で HTTPS。ESO は `caProvider`(service CA の ConfigMap)で検証 |
| Namespace のなりすまし | Namespace は ESO が設定する `{{ .remoteRef.namespace }}` から取る。ClusterSecretStore はクラスタ管理者だけが作れる |
| 権限の範囲 | 読める範囲は **OCI の IAM ポリシー**で Namespace(SA)ごとに決まる。検証で、別の SA は 404 で拒否されることを確認済み(oci-workload-identity.md 8.10) |
| `default` SA を使うことの影響 | アプリの Pod も `default` SA のトークンを持つが、交換には OAuth クライアントのシークレットが要る。シークレットはブローカーの Namespace にしかないので、Pod 単独では RPST を取れない |
| システム Namespace | 既定で `default`、`openshift`、`openshift-*`、`kube-*` を拒否(`NAMESPACE_DENY_REGEX`) |
| ログ | シークレットの値は出力しない(Namespace、名前、HTTP ステータス、所要時間のみ) |
| ブローカーの権限 | 全 Namespace の `default` SA のトークンを作れる。ブローカーの Namespace への権限(Pod の exec、Secret の参照など)は、プラットフォーム管理者に限定する |

**残るリスク・制約**

- Red Hat のサポート: OCI Vault 自体が Red Hat の動作確認の対象外のため、Webhook プロバイダーを使うかどうかに関わらず、この構成は Red Hat のサポート対象にならない前提とする。ブローカーは自前で保守する。
- ブローカーのコード、イメージ、脆弱性対応は自社で保守する。
- 同じアイデンティティ・ドメインに複数のクラスタを登録すると、発行者(`https://kubernetes.default.svc`)が同じため区別できない(oci-workload-identity.md 8.4)。

## 3. ファイル

| ファイル | 内容 |
|---|---|
| `tools/oci-wi-broker/*.go` | ブローカー本体(Go、依存は OCI Go SDK v65.119.0 のみ) |
| `tools/oci-wi-broker/*_test.go` | テスト(下記) |
| `tools/oci-wi-broker/Dockerfile` | UBI9 の go-toolset でビルドし、ubi-minimal で動かす |
| `yaml/eso/oci-wi-broker/01-namespace-rbac.yaml` | Namespace、SA、ClusterRole(`default` SA のトークン作成のみ)、ClusterRoleBinding |
| `yaml/eso/oci-wi-broker/02-secrets_example.yaml` | OAuth クライアントの資格情報と共有トークンの Secret の書式(値は入れない) |
| `yaml/eso/oci-wi-broker/03-build.yaml` | ImageStream と BuildConfig(クラスタ内でビルド) |
| `yaml/eso/oci-wi-broker/04-deployment.yaml` | Deployment(restricted SCC で動く設定) |
| `yaml/eso/oci-wi-broker/05-service-networkpolicy.yaml` | Service(service CA の証明書)、CA の ConfigMap、NetworkPolicy |
| `yaml/eso/oci-wi-broker/06-clustersecretstore.yaml` | 共通の ClusterSecretStore(webhook) |
| `yaml/eso/oci-wi-broker/07-externalsecret.yaml` | アプリ側が書く ExternalSecret の例 |
| `docs/oci-wi-broker-spec.md` | 仕様書(目的、要素技術、インターフェース、設定、セキュリティ、制約、保守) |
| `tools/oci-wi-broker/scripts/*.sh` | 信頼設定の `request.json` の作成、デプロイ、片付けのスクリプト。使い方は [oci-wi-broker-rebuild.md](oci-wi-broker-rebuild.md) |

**ブローカーの設定(環境変数)**

| 変数 | 必須 | 既定値 | 内容 |
|---|---|---|---|
| `OCI_DOMAIN_URL` | ✔ | — | アイデンティティ・ドメインの URL(`https://idcs-...identity.oraclecloud.com`、パスなし) |
| `OCI_CLIENT_ID` / `OCI_CLIENT_SECRET` | ✔ | — | 信頼設定の `oauthClients` に登録した OAuth クライアント |
| `OCI_REGION` | ✔ | — | Vault のリージョン |
| `OCI_VAULT_ID` | ✔ | — | 読み取り先の Vault の OCID |
| `AUTH_TOKEN_FILE` | ✔ | — | ESO と共有するトークンのファイル(32 文字以上) |
| `OCI_RES_TYPE` | | `k8sworkload` | 信頼設定の `impersonatingResource` と一致させる |
| `SERVICE_ACCOUNT_NAME` | | `default` | 各 Namespace で使う SA 名(RBAC の `resourceNames` も合わせる) |
| `SA_TOKEN_AUDIENCES` | | なし | SA のトークンの audience(カンマ区切り) |
| `SA_TOKEN_EXPIRATION_SECONDS` | | `600` | SA のトークンの有効期間(600 以上) |
| `NAMESPACE_ALLOW_REGEX` / `NAMESPACE_DENY_REGEX` | | `^.*$` / `^(default\|openshift\|openshift-.*\|kube-.*)$` | 対象にする Namespace |
| `LISTEN_ADDR` | | `:8443` | 待ち受けアドレス |
| `TLS_CERT_FILE` / `TLS_KEY_FILE` | | なし | 両方指定すると HTTPS |

## 4. テスト(2026-12-15、クラスタ・OCI には接続せず)

`go vet` と `go test -race` で、すべて成功 ✔。

| テスト | 確認内容 |
|---|---|
| `TestHandleGetSecret` | 正常応答(`{"value": ...}`、`Cache-Control: no-store`)、トークンなし・誤りは 401、GET 以外は 405、不正な Namespace・シークレット名は 400、システム Namespace は 403、OCI の 404 は 404、OCI のエラーは 502 |
| `TestFetcherIsCachedPerNamespace` / `TestFactoryErrorIsNotCached` | Namespace ごとに 1 回だけ OCI クライアントを作る(並行アクセスでも)。作成に失敗したらキャッシュしない |
| `TestLoadConfig*` / `TestDefaultNamespaceRules` | 設定の既定値と、不正な設定の拒否 |
| `TestTokenMinter` | 偽の API サーバーに対する TokenRequest の形式(パス、Bearer、有効期間) |
| `TestTokenExchangeRequest` | 偽のアイデンティティ・ドメインに届く交換リクエストが、検証で成功した curl と同じになること(`/oauth2/v1/token`、Basic 認証、`grant_type`、`requested_token_type=urn:oci:token-type:oci-rpst`、`res_type=k8sworkload`、`subject_token_type=jwt`、`subject_token`、DER の RSA 公開鍵の `public_key`)。RPST がキャッシュされること |
| `TestOCIFetcher` | 偽の Vault に対して、RPST で署名した `getByName` を呼び、Base64 の値を復号すること。404 を「見つからない・権限なし」として扱うこと |

```bash
cd tools/oci-wi-broker
go vet ./... && go test -race ./...
```

## 5. クラスタでの検証(2026-12-15 実施、すべて成功)

> 作り直す・片付けるときは、この節の個別のコマンドではなく [oci-wi-broker-rebuild.md](oci-wi-broker-rebuild.md) のスクリプトを使う。

クラスタと OCI を変更する手順は、実施前に承認を取った。結果は 5.1 にまとめる。

| # | 手順 | 変更 | 確認 |
|---|---|---|---|
| 0 | ESO の上流のバージョンが v0.20.0 以降か確認する(`{{ .remoteRef.namespace }}` が使えるか) | なし | **✔ 完了(2026-12-15)。** Operator 1.2.1 のオペランドは `app.kubernetes.io/version: 2.5.0`。上流の v2.5.0(2026-05-15)に、Namespace を渡す変更(上流のコミット `92c34dbe`、v0.20.0 で追加)が含まれることをソースで確認 |
| 1 | `01-namespace-rbac.yaml` を適用 | OCP | ✔ Namespace、SA、ClusterRole、ClusterRoleBinding を作成 |
| 2 | Secret を作成(OAuth クライアントの資格情報、共有トークン) | OCP | ✔ 値は `read -s` と `openssl rand` で作り、画面・履歴に残さない。**共有トークンの末尾の改行は必ず落とす**(5.1 の注意 1) |
| 3 | `03-build.yaml` を適用し、`oc start-build --from-dir` でビルド | OCP | ✔ `oci-wi-broker-1` が `Push successful` |
| 4 | `04-deployment.yaml`(値を置き換え)、`05-service-networkpolicy.yaml` を適用 | OCP | ✔ Pod が 1/1 Running、`tls:true`。Service CA の証明書(`kubernetes.io/tls`)と CA の ConfigMap(`service-ca.crt`)が作られた |
| 5 | ESO から 8443 番に通信できるようにする | OCP | ✔ **必要だった。** `external-secrets` には `eso-sys-deny-all-traffic` があり、コントローラーの egress は 6443・8080・DNS と、`ExternalSecretsConfig` の TCP 443 だけ。NetworkPolicy は Pod のポート(8443)で判定される。`ExternalSecretsConfig` の `controllerConfig.networkPolicies` に 1 件追加した(下のコマンド)。Operator が NetworkPolicy を作り、Operator を止める必要はない |
| 6 | OCI のポリシーに `wi-test:default` の許可を追加 | OCI | ✔ 既存の `wi-test:wi-test` の行と同じ形で 2 行目に追加 |
| 7 | `06-clustersecretstore.yaml` を適用 | OCP | ✔ `READY=True`(手順 5 の前は `dial tcp ...:443: i/o timeout` で `False`。Webhook プロバイダーは作成時に接続先へ TCP で接続できるかを確かめる) |
| 8 | `wi-test` に ExternalSecret(`eso-demo-password`)を作成 | OCP | ✔ `SecretSynced`。値の長さ 20 文字で、[oci-workload-identity.md](oci-workload-identity.md) の手順 7 の値と一致。ブローカーのログは `status:200`(1 回目 559 ms、RPST を使い回す 2 回目 20 ms) |
| 9 | 粒度: ポリシーのない Namespace で同じ ExternalSecret を作成 | OCP | ✔ `wi-test-b` で `SecretSyncedError`、Secret は作られない。ブローカーのログは `status:404`(Vault の NotAuthorizedOrNotFound) |

```bash
# 手順 0: ESO のバージョン(ラベルか、起動ログ)
oc -n external-secrets get deploy external-secrets -o jsonpath='{.metadata.labels}{"\n"}{.spec.template.metadata.labels}{"\n"}'
oc -n external-secrets logs deploy/external-secrets | grep -i -m3 version

# 手順 2: Secret(値は画面に出さない)
read -rp 'OAuth client ID: ' CID; read -rsp 'OAuth client secret: ' CSEC; echo
oc -n oci-wi-broker create secret generic oci-wi-broker-oauth --from-literal=client-id="$CID" --from-file=client-secret=<(printf %s "$CSEC")
unset CID CSEC
oc -n oci-wi-broker create secret generic oci-wi-broker-auth --from-file=token=<(openssl rand -hex 32 | tr -d '\n')  # 末尾の改行を必ず落とす(残ると ESO が Authorization ヘッダーを作れない)
oc -n oci-wi-broker label secret oci-wi-broker-auth external-secrets.io/type=webhook

# 手順 3: ビルド(リポジトリを取得した場所で)
oc apply -f yaml/eso/oci-wi-broker/03-build.yaml
oc -n oci-wi-broker start-build oci-wi-broker --from-dir=tools/oci-wi-broker --follow

# 手順 5: ESO のコントローラーから oci-wi-broker の 8443 番への egress を追加(既存の 443 番の許可は残る)
oc patch externalsecretsconfigs cluster --type=json -p '[{"op":"add","path":"/spec/controllerConfig/networkPolicies/-","value":{"name":"allow-oci-wi-broker-egress","componentName":"ExternalSecretsCoreController","egress":[{"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"oci-wi-broker"}}}],"ports":[{"protocol":"TCP","port":8443}]}]}}]'
```

### 5.1 結果と注意点

**結論: API キーを使わずに、OCI Vault → ブローカー → ESO → OpenShift の Secret まで同期できた。権限は Namespace ごとに分かれている。**

| 確認 | 結果 |
|---|---|
| `wi-test`(ポリシーあり) | `SecretSynced`、値の長さ 20、ブローカーは `200` |
| `wi-test-b`(ポリシーなし、アプリ担当者が新しく作った Namespace の想定) | `SecretSyncedError`、Secret なし、ブローカーは `404` |
| Namespace の追加でやること | OCI のポリシーに 1 行足すだけ(ブローカー、ClusterSecretStore、NetworkPolicy は変えない) |

ハマった点:

1. **共有トークンの末尾の改行。** 最初は `--from-file=token=<(openssl rand -hex 32)` で作ったため、値の末尾に `\n` が入った。ブローカーは読み込み時に前後の空白を落とすので起動できたが、ESO はヘッダーのテンプレート `Bearer {{ .auth.token }}` に値をそのまま入れる。Go の `net/http` は改行を含むヘッダーを送らないので、ESO のログは次のようになり、リクエストはブローカーに届かなかった。

   ```
   failed to call endpoint: Get "https://oci-wi-broker.oci-wi-broker.svc/v1/secrets?namespace=wi-test&name=eso-demo-password": net/http: invalid header field value for "Authorization"
   ```

   ExternalSecret の状態には `could not get secret data from provider` としか出ないため、原因は ESO 本体のログで確認する。確認は `oc -n oci-wi-broker get secret oci-wi-broker-auth -o jsonpath='{.data.token}' | base64 -d | tail -c 1 | od -c` で行い、`\n` が出れば改行が入っている。`| tr -d '\n'` を付けて作り直し、ブローカーを `oc rollout restart` すると直った。
2. **ESO の egress。** この環境の `ExternalSecretsConfig` では、ESO のコントローラーの egress は TCP 443 だけが許可されている。手順 5 を入れるまで、ClusterSecretStore は `dial tcp <Service の IP>:443: i/o timeout` で `READY=False` だった。Service のポートは 443 だが、NetworkPolicy は転送先の Pod のポート 8443 で判定される。
3. **ブローカーのログの `http: TLS handshake error ... EOF`。** ClusterSecretStore の確認(TCP で接続してすぐ切断する)によるもので、問題ない。

ブローカーへのリクエストは、1 件ごとに `"msg":"request"` の行がログに出る(Namespace、シークレット名、ステータス、所要時間。値は出さない)。この行がなければ、リクエストはブローカーに届いていない。
