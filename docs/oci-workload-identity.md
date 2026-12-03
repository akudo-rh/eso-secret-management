# OCI Vault 認証パターン: Workload Identity

OpenShift on OCI 上の ESO が OCI Vault からシークレットを取得するときの認証方式のうち、**Workload Identity** (ServiceAccount 単位の認証) の処理方式を、User Principal (API キー)・Instance Principal と比較できる形でまとめる。

- 前提: リクエスト元の OpenShift クラスタは OCI 内 (OCI コンピュートインスタンス上)。ROSA など OCI 外からのアクセスは対象外
- 確度の凡例: **✔** 公式情報・実績で確認 / **△** 知識・推定 (要検証) / **？** 未確認
- 本書の Workload Identity は**未検証**。最大の論点は、OpenShift 上の ESO がこの方式を使えるかどうか (2.4 と 7 章)

## 1. 位置づけ

3 方式のうち、Workload Identity は **ServiceAccount (SA) 単位**で権限を分けられ、**秘密鍵を OpenShift に置かない**。AWS の STS (ROSA で検証済み) と同じ考え方で、アプリの Namespace ごとに取得できるシークレットを OCI の IAM で分離できる。本命と位置づける。

ただし、OCI 側の仕組みが 2 種類あり、ESO が対応しているのは **OKE 向け**の方だけである。ここを分けて理解する必要がある。

| 仕組み | 対象 | 概要 | ESO の対応 |
|---|---|---|---|
| OKE の Workload Identity | OKE の Enhanced クラスタのみ ✔ | SDK の OKE 用プロバイダーが認証する。IAM ポリシーに `request.principal.type = 'workload'`、Namespace、SA 名、クラスタ OCID を書く ✔ | ESO の `principalType: Workload` ✔ (公式は OKE 向けと明記) |
| アイデンティティ・ドメインのトークン交換 | OKE 以外 (OpenShift など) | 外部の JWT を、OCI の短期トークン (UPST) に交換する ✔ | **？ 未確認** (ESO の対応が見えていない) |

本書は、OpenShift に当てはまる後者 (トークン交換) を前提に説明する。なお、OCI の自己管理 Kubernetes 向け Workload Identity の解説ブログは、今回取得できなかった (HTTP 403)。具体的な手順は公式の資料で確認が必要。

## 2. 処理の流れ

![Workload Identity の処理の流れ: ESO が ServiceAccount の JWT を取得し、アイデンティティ・ドメインで OCI の短期トークンに交換して OCI Vault からシークレットを取得する](images/workload-identity-flow.svg)

| # | 処理 | 説明 |
|---|---|---|
| ① | SA の JWT の取得 | ESO は、SecretStore の `serviceAccountRef` で指定された SA について、短期の JWT (SA トークン) を OpenShift の API から取得する (`TokenRequest`)。SA を指定しない場合は、ESO 自身の SA のトークンを使う ✔ |
| ② | トークン交換 | ESO は、JWT を OCI のアイデンティティ・ドメインに提示し、OCI の短期トークン (UPST) に交換する。ドメインは、信頼設定 (Identity Propagation Trust) に登録された発行者の公開鍵 (JWKS) で JWT の署名を検証し、対応付けの規則に合う**サービスユーザー**のトークンを発行する ✔ |
| ③ | シークレットの取得 | ESO は、UPST で署名したリクエストで OCI Vault にアクセスする。そのサービスユーザー (が属するグループ) に許可されたポリシーの範囲だけが通る |

**User Principal との本質的な違い:** 秘密鍵を持たず、権限の主体がユーザーではなく **SA** になる。

### 2.1 トークン交換の API (参考)

アイデンティティ・ドメインの `/oauth2/v1/token` に対して、次のパラメータで交換する ✔。

| パラメータ | 値 |
|---|---|
| `grant_type` | `urn:ietf:params:oauth:grant-type:token-exchange` |
| `requested_token_type` | `urn:oci:token-type:oci-upst` |
| `subject_token` | SA の JWT |
| `subject_token_type` | `jwt` |
| `public_key` | 呼び出し側が生成した公開鍵 (UPST に埋め込まれ、以降のリクエストの署名の検証に使われる) |

呼び出し側は、OAuth クライアント (機密アプリケーション) の資格情報で認証する。UPST の有効期間は、公式ドキュメントに数値の記載がない (？)。

### 2.2 「鍵を持たない」の範囲
- SA の JWT と UPST は短期で、長期の秘密鍵は不要。
- ただし、トークン交換には **OAuth クライアントの資格情報 (クライアント ID・シークレット)** が要る。これは長期の秘密として OpenShift に置くことになる (△)。
- このシークレット単体では、UPST を得られない。クラスタが署名した有効な JWT と、規則に合う SA が必要 (△)。User Principal の API キーより漏えい時の影響は小さいが、保管方法の検討は要る。

### 2.3 OKE の Workload Identity との違い
OKE では、クラスタ・Namespace・SA の組み合わせが IAM ポリシーに直接書ける ✔。動的グループとは併用できない ✔。OpenShift (トークン交換) では、**サービスユーザー**を介してポリシーを書く。SA とサービスユーザーの対応付けは、信頼設定の規則で行う。

### 2.4 ESO で使えるか (最大の論点)
ESO の OCI プロバイダーの `principalType: Workload` は、OKE の仕組みに基づく ✔ (公式は OKE 向けと明記)。OpenShift では、次のどれになるかを検証する。

| 結果 | 内容 |
|---|---|
| a. そのまま動く | OKE 固有の取得経路に依存しない場合。可能性は低いと見ている (△) |
| b. 動かない | OKE 固有の経路が無く失敗する場合。トークン交換に対応するには、ESO の機能追加 (上流への貢献など) か、外付けの仕組みが要る (△) |
| c. 設定で回避できる | 環境変数や設定で、トークンの取得先を差し替えられる場合 (？) |

b の場合、Red Hat のサポート範囲の確認も要る (OCI Vault 自体が Red Hat の動作確認の対象外であることに加えて、独自の拡張になるため)。

## 3. 事前準備 (OCI 側) と ESO 側の設定

### 3.1 OCI 側 (アイデンティティ・ドメイン)

1. **サービスユーザーとグループ:** アプリ (または環境) ごとにサービスユーザーを作り、グループに入れる。サービスユーザーは、対話サインイン・API キー・パスワードを持たない ✔。
2. **ポリシー:** グループに、必要なシークレットの読み取りだけを許可する。
   ```
   Allow group '<identity_domain>'/'<group_a>' to read secret-bundles in compartment <compartment>
     where target.secret.name = 'app-a-*'
   ```
   - ドメインを指定したグループの書き方と、`where` 句の変数・ワイルドカードは、検証時に確認する (△)。
3. **OAuth クライアント:** トークン交換を呼び出す、機密アプリケーションを作る ✔。非管理者用のアプリとし、信頼設定を管理するアプリとは分ける ✔。
4. **信頼設定 (Identity Propagation Trust):** クラスタの SA の発行者を信頼し、SA をサービスユーザーに対応付ける ✔。

```json
{
  "name": "openshift-<cluster>",
  "type": "JWT",
  "active": true,
  "issuer": "<クラスタの SA 発行者 (issuer) の URL>",
  "publicKeyEndpoint": "<発行者の JWKS の URL>",
  "oauthClients": ["<OAuth クライアント ID>"],
  "allowImpersonation": true,
  "impersonationServiceUsers": [
    { "rule": "sub eq system:serviceaccount:app-a:app-a-sa", "value": "<サービスユーザー a の ID>" },
    { "rule": "sub eq system:serviceaccount:app-b:app-b-sa", "value": "<サービスユーザー b の ID>" }
  ],
  "subjectType": "User",
  "schemas": ["urn:ietf:params:scim:schemas:oracle:idcs:IdentityPropagationTrust"]
}
```
- フィールド名は OCI の公式ドキュメントに基づく ✔。ただし、公式ドキュメント内で `impersonationServiceUsers` と `impersonatingServiceUsers` の表記が揺れているため、API のスキーマで確認する。
- SA の JWT の `sub` は、`system:serviceaccount:<namespace>:<sa名>` の形式 (Kubernetes の標準) ✔。
- 規則は、先に合致したものが使われる。どれにも合わなければ失敗する ✔。

### 3.2 ESO 側 (OpenShift)

認証情報の Secret は不要 (トークン交換用の資格情報を除く)。SecretStore は、アプリの Namespace に作り、その Namespace の SA を参照する。

```yaml
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata:
  name: oci-vault
  namespace: app-a
spec:
  provider:
    oracle:
      region: ap-tokyo-1
      vault: '<vault_ocid>'
      principalType: Workload
      serviceAccountRef:
        name: app-a-sa
```
- フィールド名は ESO 公式 (OKE 向けの例) に基づく ✔。ClusterSecretStore の場合のみ、`serviceAccountRef` に `namespace` が必要 ✔。
- ESO のコントローラーが、他の Namespace の SA のトークンを作成する権限を持つ必要がある (△)。
- 2.4 のとおり、OpenShift 上でこの設定のまま動くかは未検証。

## 4. 粒度: SA ごとの分離

![粒度: SA ごとに別のサービスユーザーに対応付けることで、アプリ A は app-a-* だけ、アプリ B は app-b-* だけを取得できる](images/workload-identity-granularity.svg)

- アプリの Namespace ごとに SecretStore と SA を作り、SA ごとに別のサービスユーザー・ポリシーに対応付ける。**アプリ間の分離を OCI の IAM で担保**できる。Instance Principal ではできない点。
- SecretStore (Namespace 単位) は、同じ Namespace の SA しか参照できない ✔。他の Namespace の SA を参照できる ClusterSecretStore の作成は、プラットフォームチームに限定する (RBAC)。

### 4.1 運用上の課題 (すべて OCI 側の設定と OpenShift の構成に関わる)

| 課題 | 内容 | 確度 |
|---|---|---|
| クラスタの見分け方 | 信頼設定の `issuer` は一意。OpenShift の既定の発行者は全クラスタで同じ値になるため、クラスタごとに発行者を変えるか、環境ごとにアイデンティティ・ドメインを分ける | △ |
| 発行者の公開鍵 (JWKS) の取得 | `publicKeyEndpoint` は OCI が取得できる URL が必要。クラスタ内部の URL では取得できない。公開できない場合は、`publicCertificate` で証明書を直接登録する (その場合、署名鍵の変更のたびに更新が要る) | ✔(OCI 要件) / △(OpenShift) |
| 署名鍵の変更への追従 | OpenShift の SA の署名鍵が変わったとき、信頼設定の更新が要る (JWKS の URL で取得する場合は、公開側の更新) | △ |
| クライアントシークレットの保管 | トークン交換用 OAuth クライアントの資格情報を OpenShift に置く (2.2) | △ |
| アイデンティティ・ドメインへの通信 | クラスタからドメインのエンドポイントへ通信できること。Service Gateway で到達できるかは未確認 | ？ |
| UPST の有効期間 | 公式の数値の記載なし。更新のタイミングと、ESO の `refreshInterval` との関係を確認する | ？ |
| 監査 | UPST には、元の呼び出し元 (`source_authn_prin`) が記録される ✔ | ✔ |

## 5. 認証パターンの比較

| 観点 | User Principal (API キー) | Instance Principal | **Workload Identity** |
|---|---|---|---|
| 認証の主体 | OCI ユーザー | ノード (インスタンス) | **ServiceAccount** |
| 長期の鍵 | あり (秘密鍵を Secret に置く) | なし | なし (トークン交換用の OAuth クライアントの資格情報は要る) |
| 鍵のローテーション | 手動 | 不要 | 不要 (クライアントシークレットは別) |
| 権限の粒度 | ユーザー単位 | ノード単位 (専用ノードで緩和) | **SA 単位** |
| アプリ間の分離 | 専用ユーザーを分ければ可能 (鍵が増える) | 不可 (RBAC で担保) | **IAM で担保できる** |
| OCI 側の設定 | ユーザー、API キー、グループ、ポリシー | 動的グループ、ポリシー | サービスユーザー、OAuth クライアント、信頼設定、ポリシー |
| ESO の設定 | tenancy / user / secretRef | `principalType` のみ | `principalType: Workload` + `serviceAccountRef` |
| ESO の公式対応 | ✔ | ✔ | OKE 向けのみ ✔ (OpenShift は ？) |
| OpenShift on OCI での状況 | **検証済み** | 未検証 | **未検証 (最大の論点は ESO の対応)** |
| 設計の重さ | 軽い | 中 (専用ノード) | **重い** (発行者・JWKS・信頼設定) |
| 向く用途 | 検証、OCI 外からのアクセス | OCI 内、アプリ間の分離が不要な場合 | OCI 内、**アプリ間の分離が要る本番** |

## 6. DR (東京 → 大阪) での扱い
- アイデンティティ・ドメインとポリシーはテナンシー内の設定で、リージョンをまたいで共通 (△)。
- **大阪のクラスタは、別の発行者を持つ**ため、信頼設定を別に作る (または既存の信頼設定に追加する)。`issuer` が一意であることから、東京と大阪のクラスタで同じ設定は使えない (△)。
- 大阪のクラスタの SecretStore は、`region` と `vault` を大阪 (Vault のレプリカ) に向ける。GitOps のオーバーレイで環境ごとに切り替える。
- ドメインのエンドポイントと Vault へ、大阪のクラスタから到達できること (4.1 のとおり未確認)。

## 7. 検証の大きな手順

OCI 側の成立と、ESO の対応を**切り分ける**ため、ESO を介さない確認を先に行う。

| # | 手順 | 操作対象 |
|---|---|---|
| 1 | クラスタの SA の発行者 (issuer) を確認する。クラスタごとに一意にする方法と、JWKS を OCI から取得できる形にする方法 (公開 URL または証明書の登録) を決める | OCP |
| 2 | アイデンティティ・ドメインに、サービスユーザー、グループ、ポリシーを作る | OCI |
| 3 | トークン交換用の OAuth クライアントを作る | OCI |
| 4 | 信頼設定を作り、SA をサービスユーザーに対応付ける | OCI |
| 5 | **ESO を使わずに確認:** テスト用 Pod から SA の JWT を取り、トークン交換して UPST を取得し、OCI SDK などで OCI Vault のシークレットを読む | OCP / OCI |
| 6 | **ESO を使って確認:** SecretStore を `principalType: Workload` で作り、`Valid` になるか、ExternalSecret が同期できるかを確認する。失敗する場合は、どの段階 (OKE 固有の経路など) で失敗するかを記録する | OCP |
| 7 | 6 が失敗した場合の選択肢を整理する (ESO への機能追加、外付けの仕組み、Instance Principal や API キーへの切り替え) | — |
| 8 | **粒度の確認:** app-a の SA で app-b のシークレットが拒否されること | OCP |
| 9 | **更新追従:** OCI 側でシークレットを更新し、`refreshInterval` 後の反映を確認する | OCI / OCP |

5 が成功すれば、OCI 側の仕組みは OpenShift で成立する。6 の成否が、この方式を採れるかどうかの分かれ目になる。

## 8. 未確認事項
1. OpenShift 上の ESO で `principalType: Workload` が動くか。動かない場合、どの経路が OKE 固有で何が足りないか
2. 自己管理 Kubernetes 向けの Workload Identity の公式手順 (ブログが取得できなかったため)
3. SA の発行者の JWKS を、OCI から取得できる形にする方法 (OpenShift の `Authentication` の設定を含む)
4. 信頼設定のフィールド名 (`impersonationServiceUsers` と `impersonatingServiceUsers` の表記の揺れ)
5. ドメインを指定したグループのポリシーの書き方と、`where` 句のワイルドカード
6. UPST の有効期間と、更新の挙動
7. アイデンティティ・ドメインのエンドポイントへの通信経路 (Service Gateway で到達できるか)
8. ESO のコントローラーに必要な、SA のトークン作成の権限 (RBAC)
9. Red Hat のサポート範囲 (OCI Vault 自体が対象外のため、さらに独自の拡張になる場合)
