# OCI Vault 認証パターン: Workload Identity

OpenShift on OCI 上の ESO が OCI Vault からシークレットを取得するときの認証方式のうち、**Workload Identity** (ServiceAccount 単位の認証) の処理方式を、User Principal (API キー)・Instance Principal と比較できる形でまとめる。

- 前提: リクエスト元の OpenShift クラスタは OCI 内 (OCI コンピュートインスタンス上)。ROSA など OCI 外からのアクセスは対象外
- 確度の凡例: **✔** 公式情報・実績で確認 / **△** 知識・推定 (要検証) / **？** 未確認
- 本書の Workload Identity は**実機では未検証**。最大の論点は、OpenShift 上の ESO がこの方式を使えるかどうか (2.4 と 7 章)
- **ソース確認の結果、ESO の `principalType: Workload` は OKE 専用の経路で、OpenShift ではそのままでは動かない** (8.2)

## 1. 位置づけ

3 方式のうち、Workload Identity は ServiceAccount (SA) 単位で権限を分けられ、秘密鍵を OpenShift に置かない。
ただし、「Workload Identity 連携では、API 秘密鍵（User Principal）の保持は不要になるが、代わりにトークン交換 API を呼び出すための 『OAuth クライアントシークレット』を OpenShift 上の Secret として管理する必要がある。
つまり、長期の秘密情報が完全にゼロになるわけではなく、『単体で悪用可能な API 鍵』から『有効な SA の JWT と組み合わせないと機能しないクライアントシークレット』へリスクを低減する方式と捉えられる（長期 Secret を完全にゼロにできるのは Instance Principal のみ）。

OCI 側の仕組みが 2 種類あり、ここを分けて理解する必要がある。

| 仕組み | 対象 | 概要 | ESO の対応 |
|---|---|---|---|
| OKE の Workload Identity | OKE の Enhanced クラスタのみ ✔ | SDK の OKE 用プロバイダーが認証する。IAM ポリシーに `request.principal.type = 'workload'`、Namespace、SA 名、クラスタ OCID を書く ✔ | ESO の `principalType: Workload` ✔ (公式は OKE 向けと明記) |
| アイデンティティ・ドメインのトークン交換 | OKE 以外 (OpenShift など) | 外部の JWT を、OCI の短期トークン (UPST) に交換する ✔ | **？ 未確認** (ESO の対応が見えていない) |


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

### 2.2 トークン交換（Token Exchange）の仕組みと事前設定・責任分界点

OCI Vault に対する Workload Identity 連携では、OpenShift 側の ServiceAccount（SA）トークンを OCI 側で有効な一時トークン（UPST: User Principal Session Token）へ引き換える **「トークン交換（Token Exchange）」** の仕組みを利用します。

#### 1. トークン交換とは何か
トークン交換はリソースの変更ではなく、**実行時（ランタイム）に行われる API 呼び出し処理** です。

| 項目 | 内容 |
| :--- | :--- |
| **何をするか** | OpenShift が発行した SA の JWT を、OCI が発行するトークン（UPST）に引き換える |
| **誰が行うか** | 実行時に **ESO（呼び出し側）** が OCI のアイデンティティ・ドメインに対して行う |
| **なぜ必要か** | OCI Vault は OCI が発行したトークンで署名されたリクエストしか受け付けないため。OpenShift の JWT（他社の身分証）を OCI の身分証（UPST）に引き換える必要がある |

#### 2. 事前設定が必要なリソースと責任分界点（誰が何を変更するか）
実行時のトークン交換を成立させるため、事前に 1 回だけ各環境のリソース構成が必要です。

| 場所 | 変更・作成するリソース | 担当ロール（誰が変更するか） |
| :--- | :--- | :--- |
| **OCI（アイデンティティ・ドメイン）** | 信頼設定（Identity Propagation Trust）、OAuth クライアント、サービスユーザー、グループ、IAM ポリシー | **OCI 管理者（ドメイン管理者）** |
| **OpenShift（クラスタ基盤）** | ServiceAccount の発行者（Issuer）設定（※必要に応じた変更） | **クラスタ管理者** |
| **OpenShift（ESO 連携設定）** | `SecretStore` / `ClusterSecretStore`、OAuth クライアント資格情報を格納する Kubernetes `Secret` | **プラットフォームチーム** |

#### 3. 登場する 3 つの「身元（アイデンティティ）」の整理
トークン交換では 3 種類の異なるアイデンティティが関与するため、それぞれの役割を明確に分離して設計します。特に **OAuth クライアント** はユーザーでも SA でもなく、OCI アイデンティティ・ドメインに登録する「機密アプリケーション（Confidential Application）」であり、ここでは **ESO 自身** を代表します（信頼設定の `oauthClients` に登録して呼び出しを許可します）。

| 身元（アイデンティティ） | 何を表すか | 使う場面・役割 |
| :--- | :--- | :--- |
| **ServiceAccount（JWT の `sub`）** | 「どのアプリの代わりか」 | トークン交換時に提示する。アプリ／Namespace 単位のポリシー分離単位になる |
| **OAuth クライアント** | 「誰が交換を依頼しているか」（ESO） | トークン交換 API を呼び出す際の呼び出し元認証（クライアント ID / シークレット）に使用する |
| **サービスユーザー** | 「OCI 上で Vault を読む主体」 | 交換後に発行される UPST の主体。OCI IAM ポリシーの付与対象となる |

#### 4. OpenShift 上で保持する Secret の性質と管理要件
OAuth クライアントの資格情報（クライアントシークレット）は、OpenShift 上の Kubernetes `Secret` として保持する必要があります。したがって、**「長期の秘密情報がゼロになる」わけではなく、「漏洩時の影響範囲を局所化できる秘密情報に置き換わる」** と整理するのが正確です（長期の秘密情報を完全にゼロにできるのは OCI 上の Instance Principal のみです）。

| 観点 | API キー（User Principal） | OAuth クライアントシークレット |
| :--- | :--- | :--- |
| **漏洩した場合の影響** | その鍵単体で、OCI ユーザー権限として Vault を直接読み取れる | **単体では UPST を取得できない**（クラスタが署名した有効な JWT と、信頼規則に合致する SA が同時に必要） |
| **管理の要点** | 厳重な保管、定期ローテーション、Git 管理外での配布 | 同左（保管・ローテーション・Git 管理外での配布が必要） |

**運用時に設計すべき 3 つの管理ポイント：**
1. **保管場所の分離**: アプリケーションの Namespace には配置せず、ESO 本体側（または `ClusterSecretStore` から参照する専用 Namespace）に集約して保管する。
2. **ローテーション手順の整備**: OAuth クライアントシークレットを再発行し、OpenShift 側の `Secret` を差し替える運用手順を定義する。
3. **配布方法の統制**: 機密情報として Git リポジトリにはコミットせず、初期構築手順やセキュアな配布経路で投入する。

> **【調査・検証上の注意事項（確度について）】**
> - OAuth クライアント資格情報が必須となる前提は、OCI 公式のトークン交換（Identity Propagation Trust）仕様に基づいています。
> - 自己管理 Kubernetes（OpenShift を含む）向けの実装手順において、全く同一の要件となるかは実機検証による確認が必要です。
> - **最大の技術的論点**: そもそも External Secrets Operator（ESO）の標準 `oracle` プロバイダーが、この「JWT ＋ OAuth クライアント認証によるトークン交換フロー」をネイティブに扱えるかどうかは未検証であり、PoC での最優先確認事項となります。


### 2.3 OKE の Workload Identity との違い
OKE では、クラスタ・Namespace・SA の組み合わせが IAM ポリシーに直接書ける ✔。動的グループとは併用できない ✔。OpenShift (トークン交換) では、**サービスユーザー**を介してポリシーを書く。SA とサービスユーザーの対応付けは、信頼設定の規則で行う。

### 2.4 ESO で使えるか (最大の論点)
ESO の OCI プロバイダーの `principalType: Workload` は、OKE の仕組みに基づく ✔ (公式は OKE 向けと明記)。OpenShift では、次のどれになるかを検証する。

| 結果 | 内容 |
|---|---|
| a. そのまま動く | OKE 固有の取得経路に依存しない場合。可能性は低いと見ている (△) |
| b. 動かない | OKE 固有の経路が無く失敗する場合。トークン交換に対応するには、ESO の機能追加 (上流への貢献など) か、外付けの仕組みが要る (△) |
| c. 設定で回避できる | 環境変数や設定で、トークンの取得先を差し替えられる場合 (？) |

**→ ソース確認で b に確定した (8.2)。** c は環境変数ではできない。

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
| OpenShift on OCI での状況 | **検証済み** | 検証済み。ただし Red Hat 版 ESO では Operator 停止が必要 ([詳細](oci-instance-principal.md)) | **未検証 (最大の論点は ESO の対応)** |
| 設計の重さ | 軽い | 中 (専用ノード) | **重い** (発行者・JWKS・信頼設定) |
| 向く用途 | 検証、OCI 外からのアクセス | OCI 内、アプリ間の分離が不要な場合 | OCI 内、**アプリ間の分離が要る本番** |

## 6. DR (東京 → 大阪) での扱い
- アイデンティティ・ドメインとポリシーはテナンシー内の設定で、リージョンをまたいで共通 (△)。
- **大阪のクラスタは、別の発行者を持つ**ため、信頼設定を別に作る (または既存の信頼設定に追加する)。`issuer` が一意であることから、東京と大阪のクラスタで同じ設定は使えない (△)。
- 大阪のクラスタの SecretStore は、`region` と `vault` を大阪 (Vault のレプリカ) に向ける。GitOps のオーバーレイで環境ごとに切り替える。
- ドメインのエンドポイントと Vault へ、大阪のクラスタから到達できること (4.1 のとおり未確認)。

## 7. 検証の大きな手順

[Instance Principal の検証](oci-instance-principal.md)(7 章)の教訓を反映し、次の 2 点を方針にする。

- **手間のかかる OCI 側の構築の前に、ESO がこの方式に対応しているかを机上で確認する**(手順 0)。
- **Red Hat 版 ESO の Operator で設定できるかを確認項目に入れる**(手順 9)。Instance Principal では、必要な hostNetwork を `ExternalSecretsConfig` で設定できず、Operator を止めない限り動かなかった。

OCI 側の成立と ESO の対応を切り分けるため、ESO を介さない確認(手順 6〜7)を先に行う。

| # | 手順 | 場所 | 判定・ポイント |
|---|---|---|---|
| 0 | **ESO の実装を確認(机上):** `principalType: Workload` が呼ぶ OCI SDK の認証処理が、OKE 専用の経路か、アイデンティティ・ドメインのトークン交換かをソースで確認する | GitHub | **OKE 専用なら、この時点で 2.4 の b(そのままでは動かない)が確定する**(△)。以降は「OCI 側だけで成立するか」の検証になる |
| 1 | SA の発行者(issuer)と JWKS を確認する | OCP | 下記のコマンド。**issuer は変更しない**(クラスタ内の全 SA トークンに影響するため、変更が必要なら別途計画する) |
| 2 | テスト用 SA の JWT を発行し、`iss` と `sub` を確認する | OCP | `sub` が `system:serviceaccount:<ns>:<sa>` になっていること |
| 3 | サービスユーザー、グループ、ポリシーを作る | OCI | ポリシーは `read secret-bundles` だけでよい(Instance Principal の検証で、同期に必要な権限として確認済み) |
| 4 | OAuth クライアント(機密アプリケーション)を作る | OCI | クライアント ID とシークレットを控える。Git には入れない |
| 5 | 信頼設定(Identity Propagation Trust)を作る | OCI | JWKS を OCI から取得できない場合は `publicCertificate` で証明書を登録する。コンソールで作れなければ CLI / REST で作る(△) |
| 6 | **ESO を使わずにトークン交換:** curl でドメインの `/oauth2/v1/token` を呼び、UPST を取得する(2.1 のパラメータ) | 作業端末 | **ここで OCI 側の成立を判定する** |
| 7 | UPST で OCI Vault を読み取る(OCI CLI の security_token 認証など) | 作業端末 | 値が取れれば、OCI 側の構成は完成 |
| 8 | **ESO で確認:** SecretStore を `principalType: Workload` で作る。失敗したら、エラーメッセージの接続先から失敗の段階を特定する | OCP | Instance Principal のときと同じく、エラー文の URL・IP から「どこに接続しようとしたか」を読む |
| 9 | **Red Hat 版での回避策を確認:** 環境変数などで回避できるか(2.4 の c)。必要な変更が `ExternalSecretsConfig` で設定できるか | OCP | Red Hat 版で設定できるのは、アノテーション、ライフサイクル設定、環境変数、`nodeSelector` / `tolerations` / `affinity` など。**Deployment の直接変更は Operator に戻される** |
| 10 | **粒度の確認:** app-a の SA で app-b のシークレットが拒否されること。**更新追従:** OCI 側でシークレットを更新し、`refreshInterval` 後の反映を確認する | OCP / OCI | 手順 8 が成功した場合のみ |

**手順 1〜2 のコマンド**

```bash
# 発行者と JWKS
oc get authentication cluster -o jsonpath='{.spec.serviceAccountIssuer}{"\n"}'
oc get --raw /.well-known/openid-configuration
oc get --raw /openid/v1/jwks

# テスト用 SA の JWT を発行し、ペイロード(iss / sub / aud / exp)を確認
oc -n <ns> create sa wi-test
TOKEN=$(oc -n <ns> create token wi-test --duration=1h)
echo "$TOKEN" | cut -d. -f2 | tr '_-' '/+' | base64 -d 2>/dev/null; echo
```

- `serviceAccountIssuer` が空の場合は、既定の発行者(`https://kubernetes.default.svc`)が使われる。この URL は OCI から取得できないため、手順 5 で `publicCertificate` を使う可能性が高い(△)。

**判定の流れ**

| 手順 6〜7 | 手順 8 | 結論 |
|---|---|---|
| ✘ | — | OCI 側の構成(信頼設定・発行者・JWKS)を見直す |
| ✔ | ✔ | Workload Identity を採用候補にできる。手順 9〜10 へ |
| ✔ | ✘ | OCI 側は成立するが ESO が非対応。手順 9 で回避できなければ、ESO への機能追加、外付けの仕組み、API キー方式の継続から選ぶ |

## 8. 検証結果(2026-12-14 時点)

### 8.1 進捗

| # | 手順 | 状態 | 結果 |
|---|---|---|---|
| 0 | ESO の実装確認(机上) | **完了** | ✘ **OKE 専用の経路**。2.4 の **b(そのままでは動かない)が確定**。c(環境変数での回避)もソース上は不可(8.2) |
| 1 | issuer / JWKS の確認 | **完了** | issuer は既定の `https://kubernetes.default.svc`。JWKS の URL は API サーバー(6443)で、**認証なしでは 403**。`publicKeyEndpoint` は使えず `publicCertificate` 方式になる。署名鍵は 3 つ(8.3) |
| 2 | テスト用 SA の JWT の確認 | **完了** | `iss` は `https://kubernetes.default.svc`、`sub` は `system:serviceaccount:wi-test:wi-test`。署名鍵は `kid` `jgPSlaLE…`(4096 ビット)(8.3) |
| — | 公式手順の確認 | **完了** | Oracle のブログで、自己管理 Kubernetes 向けは **RPST + `subjectType: Resource`** の方式と判明。サービスユーザーは不要(8.4) |
| 3〜5 | OCI 側の構成 | **完了** | 承認を得て、OAuth クライアント・信頼設定・ポリシーを作成(8.5) |
| 6〜7 | curl でのトークン交換 → RPST で Vault 読み取り | **完了** | ✔ **OCI 側の仕組みは OpenShift で成立**。RPST(有効期間 20 分)でシークレットを読み取れ、値も一致(8.5) |
| 8 | ESO で SecretStore 作成 | **完了** | ✘ 予想どおり `https://172.30.0.1:12250/resourcePrincipalSessionTokens`(OKE の proxymux)への POST がタイムアウト。SA の JWT の作成までは成功(8.8) |
| 9 | Red Hat 版での回避確認 | **完了** | ✘ `ExternalSecretsConfig`(Operator 1.2.1)に環境変数の項目(`overrideEnv`)はあるが、接続先を変える手段はない(8.9) |
| 10 | 粒度の確認 | **完了** | ✔ 別の SA(`wi-test2`)は交換できるが、Vault の読み取りは 404 で拒否。SA ごとの分離は IAM ポリシーで担保できる(8.10) |

### 8.2 手順 0: ESO の `principalType: Workload` の認証経路(ソース確認)

確認したソース:

| 対象 | バージョン |
|---|---|
| ESO(上流 `external-secrets/external-secrets`) | `main` の `19f58d43`(2026-12-14)。oracle プロバイダーは `oci-go-sdk/v65 v65.129.0` を使用 |
| OCI Go SDK(`oracle/oci-go-sdk`) | `v65.129.0` |

**呼び出しの流れ** ✔(ソースで確認)

| # | 処理 | ソース |
|---|---|---|
| ① | `principalType: Workload` のとき `getWorkloadIdentityProvider()` を呼ぶ | ESO `providers/v1/oracle/oracle.go` の `constructProvider()` |
| ② | 環境変数 `OCI_RESOURCE_PRINCIPAL_VERSION=2.2` と `OCI_RESOURCE_PRINCIPAL_REGION=<region>` を ESO 自身が設定する | 同 `withOCIWorkloadIdentityEnv()` |
| ③ | `serviceAccountRef` があれば、TokenRequest(audience `api` + 指定分)で SA の JWT を作る `TokenProvider` を渡す | ESO `providers/v1/oracle/serviceaccount.go` |
| ④ | SDK の `auth.OkeWorkloadIdentityConfigurationProviderWithServiceAccountTokenProvider()` を呼ぶ。**SDK の汎用トークン交換プロバイダーは使っていない** | 同 `getWorkloadIdentityProvider()` |
| ⑤ | SDK は接続先を `https://$KUBERNETES_SERVICE_HOST:12250/resourcePrincipalSessionTokens` に固定する(`12250` は定数 `KubernetesProxymuxServicePort`) | SDK `common/auth/resource_principal_key_provider.go` |
| ⑥ | そこへ `{"podKey": <公開鍵 PEM>}` を POST し、`Authorization: Bearer <SA の JWT>` を付ける。TLS の検証には Pod の `ca.crt` を使う | SDK `common/auth/federation_client_oke_workload_identity.go` の `getSecurityToken()` |

**判定**

- 接続先は **OKE のコントロールプレーンの proxymux**(OKE 独自のエンドポイント)。アイデンティティ・ドメインの `/oauth2/v1/token`(2.1 のトークン交換)ではない。リクエスト形式も OKE 独自(`podKey`)で、OAuth クライアントの資格情報や `DomainUrl` を渡す項目もない ✔。
- ESO の CRD(`OracleProvider`)の項目は `region` / `vault` / `compartment` / `encryptionKey` / `principalType` / `auth` / `serviceAccountRef` だけで、アイデンティティ・ドメインや OAuth クライアントを指定する項目はない ✔。
- **結論: ESO の `principalType: Workload` は OKE 専用。OpenShift ではそのままでは動かない(2.4 の b)** ✔(ソース)。実機での失敗の確認は手順 8。

**環境変数で回避できるか(2.4 の c)** — ソース上は ✘

| 経路上の環境変数 | 回避に使えるか |
|---|---|
| `OCI_RESOURCE_PRINCIPAL_VERSION` / `OCI_RESOURCE_PRINCIPAL_REGION` | ✘ ESO が呼び出しのたびに上書きする |
| `OCI_KUBERNETES_SERVICE_ACCOUNT_CERT_PATH` | ✘ TLS の検証に使う CA のパスを変えるだけ |
| `KUBERNETES_SERVICE_HOST` | ✘ 接続先のホストは変えられるが、ポート `12250`・パス・`podKey` 形式は固定。しかも ESO 自身の Kubernetes API クライアント(in-cluster 設定)も同じ変数を使うため、変えると ESO が API サーバーに接続できなくなる |

**ESO に機能追加する場合の材料(2.4 の b の対応策)** ✔(ソース)

- 同じ SDK(v65.129.0)には、アイデンティティ・ドメインのトークン交換を行う汎用のプロバイダー `auth.TokenExchangeConfigurationProviderFromIssuer()` がある(`common/auth/workload_identity_federation.go`)。
  - 入力: `TokenIssuer`(JWT を返す関数)と `TokenExchangeBuilder`(`DomainUrl` / `ClientId` / `ClientSecret` / `Region` / `RequestedTokenType` / `SubjectTokenType`)
  - 動作: 3072 ビットの RSA 鍵を生成し、公開鍵(DER の Base64)を `public_key` に入れて `<DomainUrl>/oauth2/v1/token` へ `grant_type=urn:ietf:params:oauth:grant-type:token-exchange` で POST する。UPST の期限が切れたら、JWT を取り直して交換し直す(`common/auth/federation_client.go`)
- ESO 側は、既存の `TokenProvider`(SA の JWT を作る処理)を `TokenIssuer` として渡し、CRD に「ドメインの URL」と「OAuth クライアントの資格情報の Secret 参照」を追加すれば実装できる見込み(△)。上流への機能追加になるため、Red Hat 版に入るまでの時間とサポート範囲は別途確認が要る。

### 8.3 手順 1〜2: SA の発行者・JWKS・JWT

**手順 1 の結果(2026-12-14)** — `oc` で読み取りのみ。issuer は変更していない。

| 項目 | 結果 | 判断 |
|---|---|---|
| `serviceAccountIssuer` | **空**(未設定) | 既定の発行者が使われている |
| ディスカバリーの `issuer` | `https://kubernetes.default.svc` | 7 章の予想どおり。**OCI からは到達できない URL** で、かつ **全 OpenShift クラスタで同じ値**。信頼設定の `issuer` ではクラスタ(東京・大阪など)を見分けられない(4.1、6 章の課題が実機で確定) |
| `jwks_uri` | `https://api.<クラスタ名>.<ドメイン>:6443/openid/v1/jwks`(API サーバー) | OCI が `publicKeyEndpoint` で取得するには、① OCI のアイデンティティ・ドメインからこの URL に到達でき、② 認証なしで読めることが要る。**② は ✘(認証なしで 403、下記)** |
| JWKS の鍵 | 3 つ(すべて RS256)。`kid` の先頭 `LCABwxRb…`(2048 ビット)、`30hW_cTx…`(4096 ビット)、`jgPSlaLE…`(4096 ビット) | 新しい JWT がどの鍵で署名されるかは、手順 2 で JWT ヘッダーの `kid` を見て確認する。`publicCertificate` で登録する場合は、署名に使う鍵を選んで登録し、鍵が変わるたびに更新が要る |

- **認証なしでの JWKS の取得(2026-12-15):** 踏み台サーバから `curl -sk -o /dev/null -w '%{http_code}\n' <jwks_uri>`(トークンなし)を実行し、**`403`** が返った。OpenShift の既定では、匿名のユーザーは JWKS を読めない ✔(実機)。
  - したがって、信頼設定の `publicKeyEndpoint` にこの URL を指定しても、OCI は鍵を取得できない。**手順 5 は `publicCertificate`(鍵を直接登録)方式で進める**。
  - 匿名での読み取りを許可する RBAC の変更や、JWKS を外部に公開する仕組みは、クラスタの設定変更になるため今回は行わない。インターネットからの到達性は、`publicCertificate` 方式では不要になるため確認しない。
- JWKS には `x5c`(証明書)が含まれず、`n` / `e`(公開鍵)だけである。`publicCertificate` に公開鍵をそのまま登録できるか、証明書の形式が要るかは、手順 5 で確認する(？)。

**手順 2 の結果(2026-12-15)** — 承認を得て、プロジェクト `wi-test` と SA `wi-test` を作成した。JWT は TokenRequest で 1 時間の有効期間で発行し、トークン本体は記録していない。

| 項目 | audience 指定なし | audience `api`(ESO と同じ) | 判断 |
|---|---|---|---|
| ヘッダーの `alg` / `kid` | `RS256` / `jgPSlaLEi9QPyVAq65rT3mmJ6W7VYahNYUDnrdYRCQ0` | 同左 | JWKS の 3 つの鍵のうち、4096 ビットの `jgPSlaLE…` で署名されている。**手順 5 で登録する鍵はこれ** |
| `iss` | `https://kubernetes.default.svc` | 同左 | ディスカバリーの `issuer` と一致 ✔。信頼設定の `issuer` にこの値を使う |
| `sub` | `system:serviceaccount:wi-test:wi-test` | 同左 | 想定どおり ✔。信頼設定の規則(`sub eq ...`)に使う |
| `aud` | `["https://kubernetes.default.svc"]` | `["api"]` | 指定なしでは発行者の URL になる。信頼設定で `aud` を検証する場合は、どちらで交換するかを揃える |
| 有効期間(`exp` − `iat`) | 3600 秒 | 同左 | 指定どおり |
| `kubernetes.io` | Namespace `wi-test`、SA `wi-test` と UID | 同左 | Pod に紐づかない JWT(Pod の情報なし) |

- **踏み台サーバの `oc` が古い:** クライアントは 4.8.11、サーバーは 4.22.6(Kubernetes v1.35.5)。`oc create token` は 4.11 以降のコマンドのため使えず、`oc create --raw` で TokenRequest の API を直接呼んで発行した(下記)。クライアントとサーバーの版の差が大きく、サポートされる組み合わせから外れているため、**踏み台サーバの `oc` の更新を推奨**する。
- 残りの 2 つの鍵 `LCABwxRb…`(2048 ビット)と `30hW_cTx…`(4096 ビット)は、今回の JWT の署名には使われていない。過去の鍵か、署名鍵の切り替えに備えた鍵と考えられる(△)。`publicCertificate` 方式では、署名鍵が切り替わったら信頼設定を更新する必要がある(4.1)。

```bash
# 古い oc(4.10 以前)での JWT の発行: TokenRequest を直接呼ぶ
treq(){ echo "{\"apiVersion\":\"authentication.k8s.io/v1\",\"kind\":\"TokenRequest\",\"spec\":{\"expirationSeconds\":3600$1}}" \
  | oc create --raw /api/v1/namespaces/wi-test/serviceaccounts/wi-test/token -f - \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p'; }
TOKEN=$(treq "")                          # audience 指定なし
TOKEN2=$(treq ',"audiences":["api"]')     # audience api
```

**確認項目と手順 2 のコマンド**


7 章のコマンドに加え、次の値を記録する。**issuer は変更しない。**

| 確認項目 | 確認方法 | 期待・判断 |
|---|---|---|
| `serviceAccountIssuer` | `oc get authentication cluster -o jsonpath='{.spec.serviceAccountIssuer}'` | 空なら既定の `https://kubernetes.default.svc` |
| ディスカバリーの `issuer` / `jwks_uri` | `oc get --raw /.well-known/openid-configuration` | `jwks_uri` が OCI から到達できる URL か。内部 URL なら手順 5 は `publicCertificate` 方式(△) |
| JWKS の鍵の数と `kid` | `oc get --raw /openid/v1/jwks` | 鍵が複数ある場合は、署名鍵の変更期間中。登録対象の鍵を確認する |
| JWT の `iss` | 7 章のコマンドで発行した JWT | ディスカバリーの `issuer` と一致すること(信頼設定の `issuer` に使う) |
| JWT の `sub` | 同上 | `system:serviceaccount:<ns>:wi-test` |
| JWT の `aud` | 同上(`--audience` 指定なし / ありの 2 通り) | 信頼設定で `aud` を検証するかの判断材料 |

```bash
# JWT のヘッダー(kid)とペイロードを確認(jq を使用)
for i in 1 2; do echo "$TOKEN" | cut -d. -f$i | tr '_-' '/+' | base64 -d 2>/dev/null | jq .; done
```

### 8.4 公式ブログで判明した、自己管理 Kubernetes 向けの方式(2026-12-15)

Oracle のブログ「OCI enables Workload Identity support for Self-Managed Kubernetes clusters」(2026-09-24、`blogs.oracle.com/cloud-infrastructure/workload-identity-for-self-managed-k8s`)に、OKE 以外の Kubernetes 向けの公式手順がある。**3.1 と 8.5 で想定していた方式(サービスユーザーに対応付けて UPST を受け取る)とは異なる**ため、以降の手順はブログの方式に合わせる。

| 観点 | これまでの想定(3.1) | ブログの方式 ✔ |
|---|---|---|
| 交換で受け取るトークン | UPST(`urn:oci:token-type:oci-upst`) | **RPST**(`urn:oci:token-type:oci-rpst`)。`res_type=k8sworkload` を付ける |
| 信頼設定の主体 | `subjectType: User` + サービスユーザーへの対応付け | `subjectType: Resource` + `impersonatingResource: k8sworkload`。**サービスユーザーは不要** |
| 伝播するクレーム | なし | `claimPropagations: ["ext_iss"]`(発行者をポリシーで参照できる) |
| SA ごとの権限の分け方 | SA ごとにサービスユーザーとグループを作る | ポリシーの `where` 句で SA を指定する(下記) |
| 発行者の鍵 | `publicKeyEndpoint` または `publicCertificate` | `publicCertificate` に **PEM 形式の公開鍵**(`-----BEGIN PUBLIC KEY-----`)。JWKS から取る場合は JWK を PEM に変換する |
| 信頼設定の作り方 | 未確認 | OCI CLI の `oci raw-request` で `<ドメイン URL>/admin/v1/IdentityPropagationTrusts` に POST。認証はドメイン管理者のアクセストークン(マイ・プロファイル → トークンとキー → マイ・アクセストークン) |
| 交換を呼ぶ側の認証 | OAuth クライアント(機密アプリケーション) | 同左。または、ワーカーノードの Instance Principal(動的グループ + `Allow dynamic-group <名前> to {GET_RPST} in tenancy`) |
| アプリ側の実装 | 未確認 | OCI SDK の `auth.TokenExchangeConfigurationProviderFromIssuer(...)`(8.2 で見つけたもの)を、`urn:oci:token-type:oci-rpst` と `RES_TYPE` を指定して使う |

**信頼設定の例(ブログより)**

```json
{
  "name": "Kubernetes workload identity trust for <cluster-name>",
  "issuer": "<value-of-iss-from-ksat>",
  "publicCertificate": "<pem-public-key-for-kubernetes-token-issuer>",
  "type": "JWT",
  "subjectType": "Resource",
  "active": true,
  "allowImpersonation": true,
  "impersonatingResource": "k8sworkload",
  "schemas": ["urn:ietf:params:scim:schemas:oracle:idcs:IdentityPropagationTrust"],
  "oauthClients": ["<identity-domain-application-oauth-client-id>"],
  "claimPropagations": ["ext_iss"]
}
```

**ポリシーの例(本検証のシークレット読み取りに置き換えたもの)**

```
Allow any-user to read secret-bundles in compartment <compartment>
where all {
  target.secret.id = '<secret_ocid>',
  request.principal.type = 'identityfederateddomainapp',
  request.principal.name = 'system:serviceaccount:wi-test:wi-test',
  request.principal.domain.id = '<identity_domain_ocid>',
  request.principal.ext_iss = 'https://kubernetes.default.svc'
}
```

**本検証への影響**

- **サービスユーザー・グループの作成が不要**になり、OCI 側で作るものは「OAuth クライアント」「信頼設定」「ポリシー」の 3 つになる。
- 鍵の形式(9 章の 2)は解決した。手順 2 で確認した署名鍵 `jgPSlaLE…` を PEM に変換して `publicCertificate` に入れる。
- **クラスタの見分けの課題は残る(4.1)。** ポリシーは `request.principal.domain.id` と `request.principal.ext_iss` の組み合わせでクラスタを特定する。OpenShift の既定の発行者は全クラスタで `https://kubernetes.default.svc` のため、同じドメインに複数クラスタを登録すると見分けられない(△)。
- **Instance Principal での交換は OpenShift では使えない見込み。** 交換を呼ぶ Pod が IMDS に到達する必要があり、Instance Principal の検証(別資料の 7 章)と同じく Pod からは遮断される(△)。OAuth クライアントの方式で進める。
- ESO への機能追加の見通しが良くなった。ブログのアプリ側の実装は 8.2 の `TokenExchangeConfigurationProviderFromIssuer` そのもので、ESO の oracle プロバイダーにこの経路を追加すれば、公式の方式に沿った対応になる(△)。

### 8.5 手順 3〜7 の結果(2026-12-15): OCI 側の仕組みは OpenShift で成立する

**結論: ✔ OpenShift の SA の JWT を RPST に交換し、その RPST で OCI Vault のシークレットを読み取れた。** 値は OCI コンソールの値と一致した。ESO を使わずに確認したので、残る論点は ESO 側の対応(2.4 の b)だけになった。

> 公開リポジトリのため、OCID・ドメイン URL・クライアント ID などは `<...>` に置き換えている。

**作成したもの(OCI 側、承認済み)**

| # | リソース | 名前 | 場所 | 作り方 |
|---|---|---|---|---|
| 3 | (不要) | — | — | 8.4 の方式ではサービスユーザー・グループは作らない |
| 4 | OAuth クライアント(Integrated application、Confidential) | `eso-wi-test-client` | Default ドメイン | OCI コンソール |
| 5 | 信頼設定(Identity Propagation Trust) | `openshift-wi-test` | Default ドメイン | `curl` で `<ドメイン URL>/admin/v1/IdentityPropagationTrusts` に POST(HTTP 201) |
| 5 | ポリシー | `eso-wi-test-policy` | コンパートメント `<compartment>` | OCI コンソール |

**手順 4: OAuth クライアントの設定**

| 項目 | 設定 | 補足 |
|---|---|---|
| Client configuration | Configure this application as a client now | 「OAuth configuration」タブの「Edit OAuth configuration」から設定する |
| Allowed grant types | **Client credentials のみ** | 一覧に「Token exchange」はない。Client credentials だけでトークン交換できた ✔ |
| Token issuance policy(Authorized resources) | 選択しない | トークン交換には不要だった ✔ |
| App roles | 追加しない | 同上 ✔ |
| **Activate** | **必須** | 作成直後は Inactive。Inactive のまま交換すると HTTP 401 `invalid_client`(`The OAuth Client app is inactive or the OAuth Client facet is not enabled`)になる ✔(実機) |

**手順 5: 信頼設定(`request.json`)**

8.4 のブログの例に、手順 1〜2 の値を入れたもの。

```json
{
  "name": "openshift-wi-test",
  "issuer": "https://kubernetes.default.svc",
  "publicCertificate": "-----BEGIN PUBLIC KEY-----\n<署名鍵 jgPSlaLE… の PEM>\n-----END PUBLIC KEY-----",
  "type": "JWT",
  "subjectType": "Resource",
  "active": true,
  "allowImpersonation": true,
  "impersonatingResource": "k8sworkload",
  "schemas": ["urn:ietf:params:scim:schemas:oracle:idcs:IdentityPropagationTrust"],
  "oauthClients": ["<client_id>"],
  "claimPropagations": ["ext_iss"]
}
```

- `publicCertificate` には、JWKS の `kid` `jgPSlaLE…` の JWK(`n` / `e`)を PEM(`-----BEGIN PUBLIC KEY-----`、SubjectPublicKeyInfo)に変換して入れた。公開鍵のままで受け付けられ、X.509 証明書は不要だった ✔
- 作成には、ドメイン管理者のアクセストークンを使った(マイ・プロファイル → Tokens and keys → My access tokens → **Invokes identity domain APIs**、役割 **Identity Domain Administrator**、有効期限 60 分)。ブログは `oci raw-request` で作っているが、ここでは同じ API を `curl`(`Authorization: Bearer <token>`、`Content-Type: application/scim+json`)で呼んだ。**作成後、アクセストークンはローカル PC と踏み台サーバの両方から削除した。**

```bash
curl -sS -o trust-response.json -w 'HTTP %{http_code}\n' -X POST "$DOMAIN_URL/admin/v1/IdentityPropagationTrusts" \
  -H "Authorization: Bearer $AT" -H 'Content-Type: application/scim+json' --data-binary @request.json
```

**手順 5: ポリシー**

```
Allow any-user to read secret-bundles in compartment <compartment> where all {
  target.secret.id = '<secret_ocid>',
  request.principal.type = 'identityfederateddomainapp',
  request.principal.name = 'system:serviceaccount:wi-test:wi-test',
  request.principal.domain.id = '<identity_domain_ocid>',
  request.principal.ext_iss = 'https://kubernetes.default.svc' }
```

**手順 6: トークン交換(踏み台サーバから curl)** — ✔ HTTP 200

```bash
openssl genrsa -out wi-key.pem 3072
PUB=$(openssl rsa -in wi-key.pem -pubout -outform DER | base64 -w0)
SA_JWT=<8.3 の TokenRequest で発行した JWT(audience 指定なし)>
curl -sS -X POST "$DOMAIN_URL/oauth2/v1/token" -u "$CLIENT_ID:$CLIENT_SECRET" \
  -H 'Content-Type: application/x-www-form-urlencoded' \
  --data-urlencode 'grant_type=urn:ietf:params:oauth:grant-type:token-exchange' \
  --data-urlencode 'requested_token_type=urn:oci:token-type:oci-rpst' \
  --data-urlencode 'res_type=k8sworkload' \
  --data-urlencode 'subject_token_type=jwt' \
  --data-urlencode "subject_token=$SA_JWT" \
  --data-urlencode "public_key=$PUB"
# → {"token": "<RPST>"}
```

- クライアント・シークレットは `read -s` で入力し、チャット・ファイル・コマンド履歴のどこにも残していない。

**受け取った RPST の主なクレーム**

| クレーム | 値 | 意味 |
|---|---|---|
| `ptype` / `ttype` | `resource` / `res_sp` | リソース・プリンシパルのセッション・トークン |
| `res_type` / `resource_sub_type` | `identityfederateddomainapp` / `k8sworkload` | ポリシーの `request.principal.type` と、信頼設定の `impersonatingResource` に対応 |
| `var_name` | `system:serviceaccount:wi-test:wi-test` | ポリシーの `request.principal.name` |
| `var_ext_iss` | `https://kubernetes.default.svc` | ポリシーの `request.principal.ext_iss`(`claimPropagations` の効果) |
| `var_domain.id` | `<identity_domain_ocid>` | ポリシーの `request.principal.domain.id` |
| `sub` / `res_id` | `ocid1.identityfederateddomainapp.oc1.ap-tokyo-1.<...>` | 交換で作られた主体 |
| `aud` / `iss` | `oci` / `authService.oracle.com` | |
| **有効期間**(`exp` − `iat`) | **1200 秒(20 分)** | 9 章の 6(有効期間)が判明した。ESO で使う場合は、期限前に交換し直す必要がある |

**手順 7: RPST で OCI Vault を読み取り(OCI CLI 3.94.0)** — ✔ 値を取得でき、コンソールの値と一致

API キーは使わず、検証専用の設定ファイルを作った(普段の `~/.oci/config` は使わない)。

```ini
# wi-oci-config
[WI]
tenancy=<tenancy_ocid>
region=ap-tokyo-1
fingerprint=<wi-key.pem の公開鍵の MD5 フィンガープリント>
key_file=<作業フォルダ>/wi-key.pem
security_token_file=<作業フォルダ>/wi-rpst.token
```

```bash
oci --config-file wi-oci-config --profile WI --auth security_token \
  secrets secret-bundle get --secret-id <secret_ocid> \
  --query 'data."secret-bundle-content".content' --raw-output   # 値は Base64
```

**この結果から分かったこと**

- 8.4 の公式方式(RPST + `subjectType: Resource`)は、OpenShift でも動く。発行者が既定の `https://kubernetes.default.svc` で JWKS が非公開でも、`publicCertificate` で鍵を登録すればよい ✔
- OCI 内の踏み台サーバから、アイデンティティ・ドメイン(`idcs-<...>.identity.oraclecloud.com`)に到達できた(9 章の 7 の一部)。**ESO の Pod からの到達性は未確認**(Pod のネットワークの egress 制限次第)
- ESO の oracle プロバイダーに、8.2 の `TokenExchangeConfigurationProviderFromIssuer` を使う経路(RPST、`res_type=k8sworkload`)を追加すれば、ESO で使えるはず(△)

### 8.6 手順 3〜5 の OCI 側の構成(当初の想定。実際の手順は 8.5)

3.1 の内容で作る。作るものと、記録する値は次のとおり。

| リソース | 記録する値 |
|---|---|
| サービスユーザー(例: `eso-wi-test`) | ユーザーの ID(信頼設定の `impersonationServiceUsers[].value` に使う) |
| グループ + ポリシー(`read secret-bundles` のみ、対象シークレットに限定) | ポリシー文 |
| OAuth クライアント(機密アプリケーション、Client Credentials) | クライアント ID / シークレット(**Git に入れない**) |
| 信頼設定(Identity Propagation Trust) | 登録した `issuer` と、`publicKeyEndpoint` / `publicCertificate` のどちらを使ったか |

### 8.7 手順 6〜7: ESO を使わないトークン交換(UPST 前提の当初版。実際の手順は 8.5。8.4 に合わせて `requested_token_type=urn:oci:token-type:oci-rpst` と `res_type=k8sworkload` に変える)

SDK のトークン交換の実装(8.2)と同じ形式で、curl から呼ぶ。

```bash
# 作業用の鍵ペア(public_key は DER の Base64、PEM のヘッダーなし)
openssl genrsa -out wi-key.pem 3072
PUB=$(openssl rsa -in wi-key.pem -pubout -outform DER 2>/dev/null | base64 -w0)

# 手順 6: SA の JWT を UPST に交換
DOMAIN_URL=https://idcs-<id>.identity.oraclecloud.com   # ドメインの URL
TOKEN=$(oc -n <ns> create token wi-test --duration=1h)
curl -sS -X POST "$DOMAIN_URL/oauth2/v1/token" \
  -u "$CLIENT_ID:$CLIENT_SECRET" \
  -H 'Content-Type: application/x-www-form-urlencoded' \
  --data-urlencode 'grant_type=urn:ietf:params:oauth:grant-type:token-exchange' \
  --data-urlencode 'requested_token_type=urn:oci:token-type:oci-upst' \
  --data-urlencode 'subject_token_type=jwt' \
  --data-urlencode "subject_token=$TOKEN" \
  --data-urlencode "public_key=$PUB" | tee upst.json | jq 'del(.token)'
jq -r .token upst.json > wi-upst.token

# UPST のペイロード(sub / exp / source_authn_prin)を確認 → UPST の有効期間(8 章 6)を記録
cut -d. -f2 wi-upst.token | tr '_-' '/+' | base64 -d 2>/dev/null | jq '{sub, iat, exp, source_authn_prin}'
```

```bash
# 手順 7: UPST で Vault を読み取る(OCI CLI の security_token 認証)
cat > wi-oci-config <<EOF
[WI]
tenancy=<tenancy_ocid>
region=ap-tokyo-1
key_file=$PWD/wi-key.pem
security_token_file=$PWD/wi-upst.token
EOF
oci --config-file wi-oci-config --profile WI --auth security_token \
  secrets secret-bundle get --secret-id <secret_ocid> \
  --query 'data."secret-bundle-content".content' --raw-output | base64 -d
```

- 失敗時の切り分け: `invalid_grant` などのエラーは手順 5(信頼設定・`issuer`・鍵・`sub` の規則)、401 は OAuth クライアント、Vault の 404 / 401 はポリシーを疑う。
- **後片付け:** `wi-key.pem` / `wi-upst.token` / `upst.json` / `wi-oci-config` は作業後に削除する。

### 8.8 手順 8: ESO で SecretStore を作成した結果(2026-12-15)

**結論: ✘ 8.2 の予想どおり、OKE 専用の proxymux への接続で失敗した。** OCI 側の仕組みは成立している(8.5)ので、**失敗の原因は ESO の実装(OKE 専用の経路)だけ**と確定した。

承認を得て、`wi-test` プロジェクトに次の SecretStore を作成した(CRD が提供する API は `external-secrets.io/v1` のみ)。

```yaml
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata:
  name: oci-wi-test
  namespace: wi-test
spec:
  provider:
    oracle:
      region: ap-tokyo-1
      vault: <vault_ocid>
      principalType: Workload
      serviceAccountRef:
        name: wi-test
```

**結果**

| 項目 | 結果 |
|---|---|
| `STATUS` / `READY` | `InvalidProviderConfig` / `False` |
| Condition | `Ready=False InvalidProviderConfig: unable to create client` |
| イベント(Warning) | `cannot setup new oracle client: can not create client, bad configuration: failed to renew security token: failed to get security token: error Post "https://172.30.0.1:12250/resourcePrincipalSessionTokens": context deadline exceeded (Client.Timeout exceeded while awaiting headers)` |

**失敗の段階(8.2 の流れとの対応)**

| 段階 | 結果 | 根拠 |
|---|---|---|
| ① SA の JWT の作成(TokenRequest) | ✔ 成功 | SDK の `getSecurityToken()` は、SA の JWT を取得してから POST する。JWT の取得に失敗すると `error getting service account token` になるが、そのエラーではなく POST で失敗しているため。**Red Hat 版 ESO のコントローラーは、他の Namespace の SA のトークンを作成する権限を持っている**(9 章の 8) |
| ② proxymux への POST | ✘ **タイムアウト** | 接続先は `https://172.30.0.1:12250/resourcePrincipalSessionTokens`。`172.30.0.1` は OpenShift の `kubernetes` Service の ClusterIP(Pod の `KUBERNETES_SERVICE_HOST`)。この Service に 12250 番ポートはないため、応答がなくタイムアウトした |
| ③ Vault へのアクセス | 到達しない | |

**エラーメッセージの読み方**

- `172.30.0.1:12250` と `/resourcePrincipalSessionTokens` は、OKE の proxymux のアドレス(8.2 の ⑤)。OpenShift では、この接続先そのものが存在しない
- `failed to renew security token` は、SDK が RPST(OKE の Workload Identity のトークン)を取りに行って失敗したことを示す。アイデンティティ・ドメイン(`idcs-...`)には接続していない
- Instance Principal のエラー(別資料の 7.3、`169.254.169.254` への `connection refused`)と違い、ネットワークの遮断ではない。**hostNetwork などのネットワーク設定を変えても解決しない**

**参考: 同じログに出ていた、過去の検証の SecretStore**

ESO のログには、過去の検証で作った次の SecretStore のエラーも出ていた。今回の検証とは関係ないが、エラーを出し続けているので、不要なら削除する。

| Namespace / 名前 | エラー | 推定 |
|---|---|---|
| `eso-test` / `oci-vault-store` | IMDS(`169.254.169.254`)への `connection refused` | Instance Principal の検証の残り(Operator を再開したため IMDS に届かない) |
| `eso-test2` / `oci-secret-store` | `could not fetch SecretAccessKey secret: cannot find secret data for key: "privateKey"` | API キー方式の検証の残り。参照先の Secret に `privateKey` のキーがない(Secret の削除または変更) |

### 8.9 手順 9: Red Hat 版 ESO の設定で回避できるか(2026-12-15)

**結論: ✘ 回避できない。** `ExternalSecretsConfig` には環境変数を設定する項目(`overrideEnv`)がある。しかし、接続先(OKE の proxymux)を変える手段はない。クラスタの設定は変更せず、設定項目の一覧(CRD のスキーマ)と SDK のソースで判定した。

**確認した環境**

| 項目 | 値 |
|---|---|
| Operator | External Secrets Operator for Red Hat OpenShift **1.2.1**(`openshift-external-secrets-operator.v1.2.1`) |
| コントローラーのイメージ | `registry.redhat.io/external-secrets-operator/external-secrets-rhel9@sha256:110e2d03…` |
| 現在の `ExternalSecretsConfig` | `appConfig.logLevel: 1`、`controllerConfig.networkPolicies`(コントローラーの egress は **TCP 443 のみ**許可) |

**`ExternalSecretsConfig`(`operator.openshift.io`)で設定できる項目と判定**

| 項目 | 内容 | 接続先を変えられるか |
|---|---|---|
| `appConfig.proxy`(`httpProxy` / `httpsProxy` / `noProxy`) | プロキシ | ✘ OKE の proxymux 用の HTTP クライアントは、`http.Transport` に `Proxy` を指定していないため、プロキシの環境変数を使わない(SDK `common/auth/federation_client_oke_workload_identity.go` の `newOkeWorkloadIdentityHTTPClient()`) |
| `appConfig.nodeSelector` / `tolerations` / `affinity` / `resources` | スケジューリング・リソース | ✘ 接続先と無関係 |
| `appConfig.operatingNamespace` / `logLevel` / `webhookConfig` | 動作範囲・ログ・webhook | ✘ 同上 |
| `controllerConfig.networkPolicies` | NetworkPolicy | ✘ 通信を許可しても、OpenShift に 12250 番の窓口は存在しない |
| `controllerConfig.trustedCABundle` / `certProvider` | 証明書 | ✘ 接続先と無関係 |
| `controllerConfig.labels` / `annotations` | ラベル・アノテーション | ✘ 同上 |
| `controllerConfig.componentConfigs[].deploymentConfigs` | `revisionHistoryLimit` のみ | ✘ 同上。hostNetwork などは設定できない |
| `controllerConfig.componentConfigs[].overrideEnv` | **コンポーネントごとの環境変数**(`value` / `valueFrom`) | ✘ 下表のとおり、接続先を変える変数がない |
| `plugins.bitwardenSecretManagerProvider` | Bitwarden 用プラグイン | ✘ 無関係 |

**`overrideEnv` で設定できても効かない理由**(8.2 の再掲)

| 経路上の環境変数 | 結果 |
|---|---|
| `OCI_RESOURCE_PRINCIPAL_VERSION` / `OCI_RESOURCE_PRINCIPAL_REGION` | ESO が呼び出しのたびに上書きする |
| `OCI_KUBERNETES_SERVICE_ACCOUNT_CERT_PATH` | TLS の検証に使う CA を変えるだけ |
| `KUBERNETES_SERVICE_HOST` | ホストは変わるが、ポート `12250`・パス・`podKey` 形式は固定。さらに ESO 自身の Kubernetes API クライアントも同じ変数を使うため、変えると**全 SecretStore が止まる**。クラスタ全体に影響するため、実機では試していない |
| `HTTPS_PROXY` など | 上表のとおり、proxymux 用のクライアントは使わない |

**補足: NetworkPolicy について**

- 現在の設定では、ESO のコントローラーの egress は TCP 443 だけが許可されている。手順 8 のタイムアウトには、この NetworkPolicy で 12250 番が遮断されていることも関係している可能性がある(△)。ただし、許可しても接続先が存在しないので、結果は変わらない。
- ESO にトークン交換の経路が追加された場合、接続先のアイデンティティ・ドメイン(`idcs-<...>.identity.oraclecloud.com:443`)と OCI Vault(443)は、いまの NetworkPolicy のまま通れる見込み(△)。

### 8.10 粒度の確認(2026-12-15): 別の SA では Vault を読めない

承認を得て、`wi-test` プロジェクトに SA `wi-test2` を作成した。ポリシー(8.5)で許可しているのは `wi-test:wi-test` だけである。この状態で、手順 6〜7 と同じ交換・読み取りを `wi-test2` で行った。

| 確認 | 結果 | 意味 |
|---|---|---|
| `wi-test2` の JWT のトークン交換 | ✔ HTTP 200。RPST の `var_name` は `system:serviceaccount:wi-test:wi-test2`、有効期間は 1200 秒 | 信頼設定(`subjectType: Resource`)は、発行者と鍵が合えば**どの SA の交換も受け付ける**。SA を限定する条件は信頼設定にはない |
| `wi-test2` の RPST での Vault の読み取り | ✘ **404 `NotAuthorizedOrNotFound`**(`Authorization failed or requested resource not found.`) | **SA ごとの分離は OCI の IAM ポリシーで担保できる** ✔(実機) |

- 交換自体はどの SA でもできるため、**守りの要はポリシー**(`request.principal.name` などの条件)と、OAuth クライアントの資格情報の管理である。クライアント・シークレットを持たない Pod は、SA のトークンがあっても交換できない。
- 同じ SA 名でも、別クラスタの SA は `request.principal.ext_iss` で区別する想定。ただし OpenShift の既定の発行者は全クラスタで同じ値のため、同じドメインに複数クラスタを登録する場合は区別できない(8.4)。

### 8.11 手順 8〜9 で予想していた結果(実施前の予想。結果は 8.8・8.9)

8.2 から、次のように予想する(△)。実機で確認し、エラー文をそのまま記録する。

| 段階 | 予想 |
|---|---|
| ① SA の JWT の作成(TokenRequest) | ESO のコントローラーに `serviceaccounts/token` の `create` 権限があれば成功する |
| ② proxymux への POST | **ここで失敗する**。接続先は `https://<KUBERNETES_SERVICE_HOST>:12250/resourcePrincipalSessionTokens`(OpenShift の既定では `172.30.0.1`)。OpenShift の `kubernetes` Service に 12250 番ポートはないため、接続拒否かタイムアウトになる。エラー文はおおむね `failed to get security token: error Post "https://172.30.0.1:12250/resourcePrincipalSessionTokens": dial tcp 172.30.0.1:12250: ...` |
| ③ Vault へのアクセス | 到達しない |
| 手順 9(Red Hat 版での回避) | ✘ の見込み。`ExternalSecretsConfig` で環境変数は設定できるが、8.2 のとおり経路を差し替える変数がない。Instance Principal と違い、hostNetwork などのネットワーク設定でも解決しない(接続先が OKE にしか存在しないため) |

### 8.12 次の検討: ESO の Webhook プロバイダーと自作ブローカー

ESO の oracle プロバイダーでは使えないため、ESO の Webhook プロバイダーから自作のブローカーを呼び、ブローカーが 8.5 のトークン交換と Vault の読み取りを行う構成で、クラスタでの同期に成功した(2026-12-15)。設計・コード・テスト・検証結果は [oci-wi-broker.md](oci-wi-broker.md) を参照。

## 9. 未確認事項
1. ~~OpenShift 上の ESO で `principalType: Workload` が動くか~~ → ソースで OKE 専用と確認 (8.2)。実機でのエラー文の確認 (手順 8) は未実施
2. ~~自己管理 Kubernetes 向けの Workload Identity の公式手順~~ → Oracle のブログで確認(8.4)。`publicCertificate` は PEM 形式の公開鍵
3. SA の発行者の JWKS を、OCI から取得できる形にする方法 (OpenShift の `Authentication` の設定を含む)
4. 信頼設定のフィールド名 (`impersonationServiceUsers` と `impersonatingServiceUsers` の表記の揺れ) → ブログの方式 (`subjectType: Resource`) では使わず、`impersonatingResource: k8sworkload` を使う (8.4)
5. ドメインを指定したグループのポリシーの書き方と、`where` 句のワイルドカード
6. ~~UPST の有効期間~~ → 8.4 の方式では RPST で、有効期間は 20 分 (8.5)。更新の挙動は ESO 側の実装次第
7. アイデンティティ・ドメインのエンドポイントへの通信経路 (Service Gateway で到達できるか)
8. ~~ESO のコントローラーに必要な、SA のトークン作成の権限 (RBAC)~~ → Red Hat 版 ESO の既定の権限で、他の Namespace の SA のトークンを作成できた (8.8)
9. ~~Red Hat のサポート範囲~~ → OCI Vault 自体が対象外のため、問い合わせの前提を満たさない。自前で保守する前提とする ([oci-wi-broker.md](oci-wi-broker.md) §2)
