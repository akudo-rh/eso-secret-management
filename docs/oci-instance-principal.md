# OCI Vault 認証パターン: Instance Principal

OpenShift on OCI 上の ESO が OCI Vault からシークレットを取得するときの認証方式のうち、**Instance Principal** の処理方式を、検証済みの User Principal(API キー)と比較できる形でまとめる。

- 前提: リクエスト元の OpenShift クラスタは OCI 内(OCI コンピュートインスタンス上)。ROSA など OCI 外からのアクセスは対象外
- 確度の凡例: **✔** 公式情報・実績で確認 / **△** 知識・推定(要検証) / **？** 未確認
- 本書の Instance Principal は、2026-12-14 に OpenShift on OCI で検証した。**OpenShift では通常の Pod から IMDS に到達できないため、そのままでは動作しない**。制約と検証結果は 7 章を参照

> **重要:** Red Hat 版 ESO で Instance Principal を使うには、**Operator を停止して ESO の Deployment を書き換える(hostNetwork 化する)しかない**。Operator が稼働している状態(本来あるべき運用状態)では、hostNetwork は元に戻されるため Instance Principal は使えない。

## 1. 処理の流れ

![Instance Principal の処理の流れ: ESO がノードのメタデータから ID 証明書を取得し、OCI IAM で短期トークンに交換して OCI Vault からシークレットを取得する](images/instance-principal-auth.svg)

| # | 処理 | 説明 |
|---|---|---|
| ① | ID 証明書の取得 | ESO は、動作しているノード(OCI インスタンス)のメタデータサービス(IMDS、`169.254.169.254`)から、そのインスタンス固有の ID 証明書と鍵を取得する。OCI SDK が自動で行う。SecretStore に `region` を書いても、SDK は IMDS からリージョン(`/opc/v2/instance/region`)を取得する。**OpenShift では、この通信が Pod ネットワークから遮断される(7 章)** |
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
- **シークレットの同期は `read secret-bundles` だけで動作する(✔ 検証済み)**
- SecretStore のバリデーションでは、ESO が Vault の情報を取得する(`GetVault`)。`read vaults` がないと 404(権限なし)になり、STATUS が `ValidationUnknown` になる。ただし `READY` は `True` で、同期には影響しない(✔ 検証済み)
- STATUS を `Valid` にしたい場合(監視で `Valid` 以外を検知している場合など)は、対象の Vault に絞って `read vaults` を追加する(これで `Valid` になるかは未確認、△)

```
Allow dynamic-group <dg_name> to read vaults in compartment <compartment>
  where target.vault.id = '<vault_ocid>'
```
- `target.vault.id` が条件変数として使えるかは未確認(△)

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
- **OpenShift では、通常の Pod から IMDS(`169.254.169.254`)への通信は遮断される(✔ 検証済み、`connection refused`)**。IMDS に到達できるのは、ノード自身と `hostNetwork: true` の Pod だけ。
- そのため OpenShift では、ID 情報を使える範囲は「動的グループ対象ノード上の、**hostNetwork を許可された Pod**」になる。hostnetwork 系の SCC を付与する ServiceAccount を最小限にすることが、権限の境界になる。

**対策(組み合わせて使う)**

| 対策 | 内容 | 確度 |
|---|---|---|
| ESO 専用ノード | ESO を専用ノード(MachineSet のラベル・Taint)に固定し、そのノードだけを動的グループの対象にする。一般ワーカーには権限が付かない | △ |
| ポリシーの絞り込み | 対象を特定のシークレット(名前・ID)や Vault に限定する | △ |
| IMDS への到達制限 | OpenShift では通常の Pod からの通信は既定で遮断される。追加の NetworkPolicy / EgressFirewall は不要。hostNetwork の Pod は NetworkPolicy の対象外なので、SCC の付与で管理する | ✔ |
| hostNetwork SCC の管理 | `hostnetwork-v2` などの SCC を、ESO のコントローラの ServiceAccount 以外に付与しない | △ |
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
| OpenShift on OCI での利用 | ✔ 検証済み | △ ESO を hostNetwork で動かせば同期できた。**Red Hat 版 ESO では hostNetwork を恒久的に設定できない**(7 章) | ？ ESO の設定が OKE 前提。確認中 |
| 主なリスク | 鍵の漏えい(Git・端末・Secret の閲覧) | 同一ノード上の hostNetwork Pod からの悪用 | 要確認 |
| 向く用途 | 検証、OCI 外からのアクセス | **OCI 内の本番・DR・テスト** | OKE |

### Instance Principal を選ぶ理由(OCI 内のクラスタ)
- 長期の鍵がなく、「鍵の保管とローテーション」という顧客の課題を解消できる。
- アクセス元は OCI 内のノードなので、OCI 外のクラスタ向けの制約(静的鍵が必須になる点)は当てはまらない。

### Instance Principal の弱点
- **OpenShift では ESO を hostNetwork で動かす必要がある。Red Hat 版 ESO の Operator はこれを設定できず、手で変更しても元に戻す(7 章)。**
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
| 4 | ESO を専用ノードで動かす(nodeSelector・toleration)。Red Hat 版 ESO では `ExternalSecretsConfig` の `nodeSelector` / `tolerations` / `affinity` で設定できる | OCP |
| 4a | ESO のコントローラを hostNetwork で動かす(7 章。Red Hat 版では検証目的の一時的な手順のみ) | OCP |
| 5 | SecretStore を `principalType: InstancePrincipal` で作成し、`READY` が `True` になるか確認(`read vaults` がない場合、STATUS は `ValidationUnknown`) | OCP |
| 6 | ExternalSecret を作成し、Secret が同期されるか確認 | OCP |
| 7 | **粒度の確認:** 一般ノード上の Pod から OCI Vault へのアクセスが拒否されること。専用ノード上の別 Pod が ID 情報を取得できるか | OCP |
| 8 | **更新追従:** OCI 側でシークレットを更新し、`refreshInterval` 後の反映を確認 | OCI / OCP |

## 7. OpenShift での制約と検証結果(2026-12-14)

### 7.1 検証環境
| 項目 | 内容 |
|---|---|
| クラスタ | OCI 上に構築した OpenShift(ap-tokyo-1) |
| ESO | External Secrets Operator for Red Hat OpenShift(オペランドは `external-secrets` 名前空間) |
| OCI 側 | 動的グループ、ポリシー(`read secret-bundles` のみ) |
| SecretStore | `principalType: InstancePrincipal` |

### 7.2 結果のまとめ
| # | 確認内容 | 結果 |
|---|---|---|
| 1 | SecretStore を作成(ESO は通常の Pod) | ✘ `InvalidProviderConfig`。IMDS への接続が `connection refused` |
| 2 | ノードから IMDS にアクセス | ✔ リージョンを取得できた。IMDS と OCI 側の設定は正常 |
| 3 | 通常の Pod から IMDS にアクセス | ✘ curl の終了コード 7(接続拒否)。OpenShift が Pod からの通信を遮断している |
| 4 | Red Hat 版 ESO の CRD に hostNetwork の設定項目があるか | ✘ なし(`nodeSelector` / `tolerations` / `affinity` はある) |
| 5 | ESO の Deployment を patch して hostNetwork 化 | ✘ Operator が元に戻す |
| 6 | Operator を一時停止して hostNetwork 化 | ✔ SecretStore の `READY` が `True`。STATUS は `ValidationUnknown`(`GetVault` が 404) |
| 7 | ExternalSecret を作成 | ✔ Secret が同期され、値も一致 |

**同期に成功したときの構成(Operator 停止 + Deployment 書き換え)**

![Operator を停止し、hostNetwork にした ESO コントローラが IMDS から ID 証明書を取得し、OCI IAM で認証して OCI Vault からシークレットを取得し、Secret に同期する構成](images/instance-principal-openshift-verified.svg)

| # | 処理 | 説明 |
|---|---|---|
| ① | ID 証明書・リージョンの取得 | hostNetwork のコントローラは、ノードと同じネットワークで IMDS に到達できる。通常の Pod からは遮断される |
| ② | 認証 | ID 証明書で OCI IAM に認証する。動的グループに一致するノードなので、短期トークンが発行される |
| ③ | シークレットの取得 | ポリシーで許可された `read secret-bundles` の範囲で、OCI Vault から値を取得する |
| ④ | 同期 | 取得した値を Kubernetes の Secret に書き込む |

Operator は停止しているため、hostNetwork の書き換えは元に戻されない。Operator を再開すると、①が遮断されて同期は止まる。

**結論:** Instance Principal の仕組み自体は OpenShift on OCI で動作する。ただし ESO のコントローラを hostNetwork で動かすことが前提で、**Red Hat 版 ESO ではこれを恒久的に設定する方法がない**。

> **重要ポイント:** Red Hat 版 ESO では、**Operator を停止して Deployment を書き換えない限り、Instance Principal は使えない**。
>
> | 状態 | hostNetwork | Instance Principal | 運用 |
> |---|---|---|---|
> | Operator 稼働(本来の運用状態) | 設定項目がなく、手で変更しても戻される | ✘ 使えない | ◎ 更新・設定変更・NetworkPolicy を Operator が管理 |
> | Operator 停止 + Deployment 書き換え | 維持される | ✔ 使える | ✘ 更新・設定管理が止まり、サポート外。**本番では採用不可** |

### 7.3 エラーメッセージの読み方
```
cannot setup new oracle client: failed to create a new key provider for instance principal:
failed to get the region name from http://169.254.169.254/opc/v2/instance/region:
... dial tcp 169.254.169.254:80: connect: connection refused
Instance principals authentication can only be used on OCI compute instances. ...
```
- `169.254.169.254` は OCI の IMDS。`/opc/v2/...` は IMDSv2 の固定パス(`opc` はユーザー名ではない)
- 後半の「OCI コンピュートインスタンス上でしか使えない」は SDK の定型文。今回の原因はインスタンスではなく、Pod ネットワークからの遮断

### 7.4 切り分け手順
```bash
# ノードから(成功すればリージョンが表示される)
oc debug node/<node> -- chroot /host \
  curl -s -H "Authorization: Bearer Oracle" http://169.254.169.254/opc/v2/instance/region

# 通常の Pod から(exit=7 なら遮断されている)
oc -n external-secrets run imds-test --rm -it --restart=Never \
  --image=registry.access.redhat.com/ubi9/ubi -- \
  sh -c 'curl -sS -H "Authorization: Bearer Oracle" http://169.254.169.254/opc/v2/instance/region; echo "exit=$?"'
```
- IMDSv2 は `Authorization: Bearer Oracle` ヘッダーが必須(付けないと 401)
- PodSecurity の `restricted` 違反の警告が出るが、warn モードなので Pod は起動する

### 7.5 hostNetwork 化の手順(検証目的のみ。サポート外)
Red Hat 版 ESO の Operator は Deployment を管理しているため、Operator を一時的に止めてから変更する。

```bash
# Operator の CSV を確認し、Operator を停止
oc get csv -A | grep -i external-secrets
NS=<Operator の名前空間>
CSV=$(oc -n $NS get csv -o name | grep -i external-secrets)
oc -n $NS patch $CSV --type=json \
  -p '[{"op":"replace","path":"/spec/install/spec/deployments/0/spec/replicas","value":0}]'

# コントローラの ServiceAccount に SCC を付与し、hostNetwork 化(webhook と cert-controller は不要)
oc adm policy add-scc-to-user hostnetwork-v2 -z external-secrets -n external-secrets
oc -n external-secrets patch deploy external-secrets --type=merge -p \
 '{"spec":{"template":{"spec":{"hostNetwork":true,"dnsPolicy":"ClusterFirstWithHostNet"}}}}'
oc -n external-secrets rollout status deploy/external-secrets
```

**元に戻す手順**
```bash
oc -n $NS patch $CSV --type=json \
  -p '[{"op":"replace","path":"/spec/install/spec/deployments/0/spec/replicas","value":1}]'
oc adm policy remove-scc-from-user hostnetwork-v2 -z external-secrets -n external-secrets
```
Operator が再開すると hostNetwork は外れ、SecretStore は再び `connection refused` になる(想定どおり)。

### 7.6 採用の判断
| 案 | 内容 | 評価 |
|---|---|---|
| Red Hat 版 ESO + User Principal(API キー) | 検証済みの方式 | **サポート内で運用するならこれ**。鍵の保管とローテーションが課題として残る |
| 上流版 ESO(Helm)+ Instance Principal | Helm の値で hostNetwork を設定できる見込み(△)。Red Hat 版のアンインストールが必要 | Red Hat のサポート外。ポート競合など未確認 |
| Red Hat 版 ESO + Operator 停止 + hostNetwork | 今回の検証方法 | 本番不可(Operator の更新・管理が止まる) |
| IMDS 中継用の hostNetwork Pod | ノードの ID をクラスタ内に公開することになる | 非推奨 |

## 8. 未確認事項
1. ~~OpenShift の Pod から IMDS に到達できるか~~ → **到達できない(7 章、✔)**
2. ポリシーの `where` 句の変数(`target.secret.name`、`target.vault.id` 等)。追加権限は解決済み: 同期は `read secret-bundles` のみで動く(✔)。`read vaults` の追加で `Valid` になるかは未確認(2.1、△)
3. Red Hat の ESO Operator が、OCI の Instance Principal をサポートするか(OCI Vault 自体が README で対象外のため、サポート対象外の前提)。hostNetwork を設定できないため、**現状では Red Hat 版で Instance Principal は運用できない**(7 章)
4. ESO 専用ノードを、OpenShift on OCI の MachineSet でどう作るか(タグを OCI インスタンスに付ける方法を含む)
5. Vault と IAM のエンドポイントへ Service Gateway 経由で到達できるか
6. 上流版 ESO を hostNetwork で動かす場合の、ノードのポートとの競合(メトリクス・ヘルスチェック)と、必要な SCC
7. 3 章の図(`instance-principal-granularity.svg`)は、通常の Pod が IMDS に到達できる前提で描かれている。OpenShift の結果に合わせて更新が必要

(`principalType: InstancePrincipal` は、ESO 公式で確認済み。未指定の場合の既定値でもある。意図せず Instance Principal で動く可能性があるため、SecretStore には `principalType` を必ず明示する。)
