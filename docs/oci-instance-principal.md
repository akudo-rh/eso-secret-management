# OCI Vault 認証パターン: Instance Principal

OpenShift on OCI 上の ESO が OCI Vault からシークレットを取得するときの認証方式のうち、**Instance Principal** の処理方式を、検証済みの User Principal(API キー)と比較できる形でまとめる。

- 前提: リクエスト元の OpenShift クラスタは OCI 内(OCI コンピュートインスタンス上)。ROSA など OCI 外からのアクセスは対象外
- 確度の凡例: **✔** 公式情報・実績で確認 / **△** 知識・推定(要検証) / **？** 未確認
- 本書の Instance Principal は**未検証**。手順と設定値は検証時に確認する

## 1. 処理の流れ

![Instance Principal の処理の流れ: ESO がノードのメタデータから ID 証明書を取得し、OCI IAM で短期トークンに交換して OCI Vault からシークレットを取得する](images/instance-principal-auth.svg)

| # | 処理 | 説明 |
|---|---|---|
| ① | ID 証明書の取得 | ESO は、動作しているノード(OCI インスタンス)のメタデータサービス(IMDS、`169.254.169.254`)から、そのインスタンス固有の ID 証明書と鍵を取得する。OCI SDK が自動で行う |
| ② | 認証と短期トークンの取得 | ESO は ID 証明書で署名したリクエストを OCI IAM に送る。IAM は、そのインスタンスが**動的グループ**に属するかを判定し、短期トークンを発行する。トークンは SDK が自動で更新する |
| ③ | シークレットの取得 | ESO はトークンで OCI Vault にアクセスする。**ポリシー**で、その動的グループに許可された読み取り(`read secret-bundles` 等)だけが通る |

**User Principal との本質的な違い:** 認証情報(秘密鍵)を OpenShift の Secret として持たない。ESO に渡す設定は `principalType` だけで、長期の鍵が存在しない。

## 2. 事前準備(OCI 側)と ESO 側の設定

### 2.1 OCI 側(OCI コンソールまたは CLI)

**① 動的グループ** — ESO を動かすノードだけが対象になるように、マッチングルールで絞る。

```
# コンパートメントで絞る(ノード全体が対象になるので粒度は粗い)
ALL {instance.compartment.id = '<compartment_ocid>'}

# タグで絞る(ESO 専用ノードにだけタグを付ける。推奨)
ALL {tag.<tag_namespace>.<tag_key>.value = 'eso'}
```

**② ポリシー** — 動的グループに、必要なシークレットの読み取りだけを許可する。

```
Allow dynamic-group <dg_name> to read secret-bundles in compartment <compartment>
  where target.secret.name = 'eso-demo-password'
```
- `where` 句の変数名(`target.secret.name` など)は検証時に確認する(△)
- SecretStore の検証時にシークレットの一覧取得が必要になる場合は、`inspect secrets` の追加が必要(△)

### 2.2 ESO 側(OpenShift)

認証情報の Secret(`oci-credentials`)は**不要**。SecretStore から `auth` を外し、`principalType` を指定する。

```yaml
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata:
  name: oci-vault
  namespace: eso-test
spec:
  provider:
    oracle:
      region: ap-tokyo-1
      vault: '<vault_ocid>'
      principalType: InstancePrincipal   # ESO 公式に記載 (✔)。未指定の場合の既定値も InstancePrincipal
```

ExternalSecret は User Principal の場合と同じものを使える。

## 3. 粒度の問題と対策

![粒度と対策: 対策なしでは同じノード上の Pod も ID 情報を取得できる。ESO 専用ノードに限定すると、一般ノードの Pod は拒否される](images/instance-principal-granularity.svg)

Instance Principal の信頼の単位は**インスタンス(ノード)**で、Pod や ServiceAccount ではない。

- 動的グループの対象ノード上で動く**ほかの Pod も、IMDS に到達できれば同じ ID 情報を取得できる**(△)。そのノードの Pod は、ESO と同じ Vault 権限を使えてしまう。
- OpenShift の Pod から IMDS(`169.254.169.254`)に到達できるかは、ネットワーク構成による(△)。標準では到達できる前提で設計し、検証で確認する。

**対策(組み合わせて使う)**

| 対策 | 内容 | 確度 |
|---|---|---|
| ESO 専用ノード | ESO を専用ノード(MachineSet のラベル・Taint)に固定し、そのノードだけを動的グループの対象にする。一般ワーカーには権限が付かない | △ |
| ポリシーの絞り込み | 対象を特定のシークレット(名前・ID)や Vault に限定する | △ |
| IMDS への到達制限 | 一般の名前空間から `169.254.169.254` への通信を NetworkPolicy / EgressFirewall で拒否する | △ |
| レガシー IMDS の無効化 | インスタンス設定で IMDSv1 を無効にし、IMDSv2 のみにする | △ |

## 4. 認証パターンの比較

| 観点 | User Principal (API キー) | **Instance Principal** | Workload Identity |
|---|---|---|---|
| 認証の主体 | OCI ユーザー | **ノード(インスタンス)** | ServiceAccount |
| 長期の鍵 | あり(秘密鍵とフィンガープリント) | **なし** | なし |
| クラスタ内の保管物 | 秘密鍵を Secret として保管 | **なし** | なし |
| 鍵のローテーション | 手動(OCI 側の鍵の再発行と Secret の更新) | **不要**(トークンは自動更新) | 不要 |
| 権限の粒度 | OCI ユーザー単位(ESO 専用ユーザーに絞れる) | ノード単位(専用ノード化で緩和) | ServiceAccount 単位 |
| 設定する OCI リソース | ユーザー、API キー、グループ、ポリシー | **動的グループ、ポリシー** | 同上(要確認) |
| SecretStore の設定 | tenancy / user / secretRef | **`principalType` のみ** | `principalType` + ServiceAccount 参照 |
| OpenShift on OCI での利用 | ✔ 検証済み | △ 未検証 | ？ ESO の設定が OKE 前提。確認中 |
| 主なリスク | 鍵の漏えい(Git・端末・Secret の閲覧) | 同一ノード上の Pod からの悪用 | 要確認 |
| 向く用途 | 検証、OCI 外からのアクセス | **OCI 内の本番・DR・テスト** | OKE |

### Instance Principal を選ぶ理由(OCI 内のクラスタ)
- 長期の鍵がなく、「鍵の保管とローテーション」という顧客の課題を解消できる。
- アクセス元は OCI 内のノードなので、OCI 外のクラスタ向けの制約(静的鍵が必須になる点)は当てはまらない。

### Instance Principal の弱点
- 粒度が粗い(3 章)。専用ノード化など、クラスタ設計と運用ルールが要る。
- OCI 側の設定(動的グループ・ポリシー)が、クラスタ(ノード)の構成と結びつく。ノードの追加・入れ替え時に、タグやコンパートメントがルールに合っていることが必要。

## 5. DR(東京 → 大阪)での扱い
- 動的グループとポリシーはテナンシー内で共通(リージョンをまたぐ)。大阪のクラスタのインスタンスが同じ条件(コンパートメントやタグ)に合えば、**追加の認証設定なしで動作する**見込み(△)。
- 大阪のクラスタの SecretStore は `region` と `vault` を大阪のもの(Vault レプリカ)に向ける。GitOps のオーバーレイで環境ごとに切り替える。
- OCI 内の通信なので、Direct Connect が東京のみでも影響しない。ただし Vault と IAM のエンドポイントへ、Service Gateway または NAT で到達できる必要がある(△)。

## 6. 検証の大きな手順(User Principal の検証と同じ粒度)

| # | 手順 | 操作対象 |
|---|---|---|
| 1 | ESO 専用にするワーカーノードを決める(MachineSet のラベル・Taint、OCI のタグ) | OCP / OCI |
| 2 | 動的グループを作成する(タグまたはコンパートメントで対象を指定) | OCI |
| 3 | ポリシーを作成する(対象シークレットの読み取りだけを許可) | OCI |
| 4 | ESO を専用ノードで動かす(nodeSelector・toleration) | OCP |
| 5 | SecretStore を `principalType: InstancePrincipal` で作成し、`Valid` になるか確認 | OCP |
| 6 | ExternalSecret を作成し、Secret が同期されるか確認 | OCP |
| 7 | **粒度の確認:** 一般ノード上の Pod から OCI Vault へのアクセスが拒否されること。専用ノード上の別 Pod が ID 情報を取得できるか | OCP |
| 8 | **更新追従:** OCI 側でシークレットを更新し、`refreshInterval` 後の反映を確認 | OCI / OCP |

## 7. 未確認事項
1. OpenShift の Pod から IMDS に到達できるか。到達を制限する方法と影響
2. ポリシーの `where` 句の変数(`target.secret.name` 等)と、SecretStore の検証に必要な追加権限。ESO 公式には、Instance Principal に必要なポリシーの記載がない
3. Red Hat の ESO Operator が、OCI の Instance Principal をサポートするか(OCI Vault 自体が README で対象外のため、サポート対象外の前提)
4. ESO 専用ノードを、OpenShift on OCI の MachineSet でどう作るか(タグを OCI インスタンスに付ける方法を含む)
5. Vault と IAM のエンドポイントへ Service Gateway 経由で到達できるか

(`principalType: InstancePrincipal` は、ESO 公式で確認済み。未指定の場合の既定値でもある。意図せず Instance Principal で動く可能性があるため、SecretStore には `principalType` を必ず明示する。)
