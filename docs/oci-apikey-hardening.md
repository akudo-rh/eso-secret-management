# OCI Vault: API キー方式(User Principal)のリスクを抑えて使う設計案

OpenShift on OCI で ESO から OCI Vault を使う場合の、**API キー方式を本番で使うための設計案**。README 5.2.3 の管理案を具体化したもの。

- 状態: **設計案(2026-12-16)、社内検証環境で検証中(2026-12-17)**。V1〜V5 は確認済み(8 章)。API キー方式そのものは検証済み([eso-oci-vault-verification.md](eso-oci-vault-verification.md))。本書の対策は、✔ 以外は未検証
- 確度の凡例: **✔** 検証済み・仕様で確認 / **△** 推定(要検証) / **？** 未確認

## 1. この案を検討する理由

| 方式 | 結果 | 理由 |
|---|---|---|
| Workload Identity | ESO 標準では使えない | ESO の oracle プロバイダーは OKE 専用([oci-workload-identity.md](oci-workload-identity.md) 8.2・8.8)。自作ブローカーなら動くが([oci-wi-broker.md](oci-wi-broker.md))、お客さまに提供するには自作コードの保守責任が重い |
| Instance Principal | Red Hat 版 ESO では運用できない | Pod から IMDS に届かない。hostNetwork は Operator が戻す([oci-instance-principal.md](oci-instance-principal.md)) |
| **API キー** | **ESO 標準で動く(検証済み)** | OKE 以外の Kubernetes では一般的。弱点は長期の秘密鍵をクラスタに置くこと → 本書で対策する |

方針: **ベンダー製品(ESO、OpenShift、OCI IAM)の標準機能だけで対策を重ね、自作のコードは使わない。** ESO の上流に OKE 以外の Workload Identity が入ったら、SecretStore の認証部分だけを差し替えて移行する(README 5.2.4 の段階 3)。

## 2. 何から守るか

API キーが漏れると、そのユーザーが読めるシークレットをすべて、どこからでも読まれる。漏れる経路と、使われ方を分けて考える。

| # | 脅威 | 例 |
|---|---|---|
| T1 | 鍵の持ち出し(作成時) | 作業端末に残った `.pem`、チャットやチケットへの貼り付け、Git への誤コミット |
| T2 | 鍵の持ち出し(保管中) | Secret を読める人(Namespace の管理者など)、etcd のバックアップ |
| T3 | ESO 経由での不正な読み取り | アプリ A の担当者が、ExternalSecret でアプリ B のシークレットを指定する |
| T4 | 漏れた鍵の悪用 | クラスタの外から OCI API を呼ぶ |
| T5 | 気づけない・止められない | 漏えいに気づかない、失効の手順がない、鍵が何年も使われ続ける |

## 3. 対策(層ごと)

全体像:

```
[OCI]  ESO 専用ユーザー(API キーのみ) ─ グループ ─ ポリシー(読むだけ・環境のコンパートメントだけ・クラスタの出口からだけ)
                                                             ▲ 監査ログで監視
[OpenShift]
  oci-eso-credentials Namespace(プラットフォームチームだけ)
    └ Secret: 秘密鍵 ─────────────┐
  ClusterSecretStore oci-vault ◀───┘  ← ラベル付きの Namespace だけが使える
    ▲
  アプリの Namespace(app-a)の ExternalSecret  ← 受付ポリシー: 「app-a-」で始まるシークレットだけ
```

### 3.1 OCI のユーザーと権限(T4・T5)

| # | 対策 | 内容 | 確度 |
|---|---|---|---|
| O1 | **ESO 専用ユーザーを環境ごとに 1 人** | 例: `eso-reader-dev` / `eso-reader-stg` / `eso-reader-prod`。個人のユーザーは使わない | ✔(README 5.2.3) |
| O2 | **API キー以外の使い方を無効にする** | ユーザーの「Edit user capabilities」で、API keys だけを有効にする(コンソールのパスワード、認証トークンなどは無効)。鍵が漏れても、コンソールにはログインできない | △(機能は OCI にある。設定は要確認) |
| O3 | **読むだけ・環境のコンパートメントだけ** | `Allow group eso-readers-prod to read secret-bundles in compartment prod` と `... to read vaults in compartment prod`(SecretStore の接続確認に必要)。`manage` や `use` は付けない。必要なら `where target.vault.id = '<Vault の OCID>'` で Vault も絞る | ✔(read vaults が必要なことは検証済み) / △(Vault の条件) |
| O4 | **クラスタの出口からだけ使える** | ネットワーク・ソースにクラスタの出口(NAT ゲートウェイのパブリック IP、またはサービス・ゲートウェイ経由なら VCN とワーカーのサブネット)を登録し、ポリシーに `where request.networkSource.name = '<名前>'` を付ける。鍵が漏れても、クラスタの外からは使えない | ✔(社内検証環境で確認。8.2。お客さまの経路設計は要確認) |

### 3.2 鍵の作成と置き場所(T1・T2)

| # | 対策 | 内容 | 確度 |
|---|---|---|---|
| K1 | **秘密鍵をファイルとして残さない** | 踏み台サーバで `openssl` で作り、そのまま `oc create secret` に渡す。OCI には公開鍵だけを登録する(コンソールの「Generate API key pair」でダウンロードしない)。手順は 4 章 | ✔(8.1) |
| K2 | **専用の Namespace に置く** | `oci-eso-credentials` を作り、プラットフォームチームだけが入れる。アプリの Namespace には置かない(Namespace の管理者は Secret を読めるため) | ✔(README 5.2.3) |
| K3 | **ClusterSecretStore から参照する** | `yaml/eso/oci-apikey/01-clustersecretstore.yaml`。アプリ側は SecretStore を作らず、鍵の場所も知らない | ✔(ESO の機能) |
| K4 | **etcd の暗号化** | OpenShift の `apiserver` の設定で、etcd 内の Secret を暗号化する(`aesgcm`)。etcd のバックアップから鍵を読まれないようにする | ✔(OpenShift の標準機能) |
| K5 | **Secret を読んだ記録を残す** | OpenShift の監査ログ(既定のプロファイルで Secret へのアクセスはメタデータが記録される)で、`oci-eso-credentials` の Secret を ESO 以外が読んだら気づけるようにする | △(監視の仕組みは要設計) |

### 3.3 ESO を通した読み取りの制限(T3)

API キーのユーザーは、コンパートメントのシークレットをすべて読める。**アプリ間の分離は OpenShift 側で行う。**

| # | 対策 | 内容 | 確度 |
|---|---|---|---|
| E1 | **使える Namespace を限定する** | ClusterSecretStore の `conditions` で、ラベル `eso.oci-vault/enabled=true` の Namespace だけに許可する。Namespace のラベルはクラスタ管理者しか変えられない(プロジェクトの管理者は Namespace 自体を編集できない) | ✔(8.1) / △(ラベルの権限は要確認) |
| E2 | **シークレット名の決まりを強制する** | OCI のシークレット名を `<Namespace>-<名前>` とし、Kubernetes 標準の **ValidatingAdmissionPolicy** で「自分の Namespace 名で始まる名前しか指定できない」ようにする(`yaml/eso/oci-apikey/02-validatingadmissionpolicy.yaml`)。`dataFrom.find`(まとめて取得)と、項目ごとの `sourceRef` は禁止する | ✔(8.3) |
| E3 | **SecretStore・ClusterSecretStore を作れる人を限定** | ClusterSecretStore はクラスタ管理者だけ(既定)。アプリ担当者に SecretStore の作成権限を与える場合も、OCI の鍵を持っていないので、この ClusterSecretStore の権限は使えない | ✔ |
| E4 | **ESO を最新に保つ** | Red Hat 版 Operator の更新に追従する | ✔ |

E2 の例:

| Namespace | 指定したシークレット名 | 結果 |
|---|---|---|
| `app-a` | `app-a-db-password` | 作成できる |
| `app-a` | `app-b-db-password` | **作成を拒否** |
| `app-a` | `dataFrom.find`(正規表現でまとめて取得) | **作成を拒否** |

### 3.4 鍵のローテーションと失効(T5)

| # | 対策 | 内容 | 確度 |
|---|---|---|---|
| R1 | **定期的に入れ替える(例: 90 日)** | OCI の API キーは 1 ユーザーに 3 つまで登録でき、有効期限はない。新しい鍵を追加 → 使えることを確認 → Secret を更新 → 同期を確認 → 古い鍵を削除、の順で、止めずに入れ替える(4.3) | ✔(8.4) |
| R2 | **鍵の年齢を確認する** | `oci iam user api-key list --user-id <ユーザー>` の作成日時で、期限を過ぎた鍵がないかを定期的に確認する | ✔ |
| R3 | **漏えい時はすぐ失効** | コンソールでその API キーを削除する。**削除が反映されるまで、しばらく使える可能性がある**(8.4)ため、その間は O4 の通信元の条件が守りになる。そのあと 4.3 の手順で新しい鍵を入れる | △(削除直後に、古い鍵の要求が 401 ではなく 404 になった。8.4) |
| R4 | **使われ方を監視する** | OCI の監査ログで、ESO 専用ユーザーの操作を見る。`GetSecretBundle` と `GetVault` 以外の操作や、クラスタの出口以外からの呼び出しがあれば通知する(Logging + Monitoring のアラーム、または Cloud Guard)。設計は [oci-apikey-monitoring.md](oci-apikey-monitoring.md) | △(設計案あり。V6) |

## 4. 手順(案)

### 4.1 OCI 側(OCI コンソール)

1. ユーザー `eso-reader-<環境>` を作る。メールは通知を受ける共有アドレス。capabilities は **API keys のみ**(O2)
2. グループ `eso-readers-<環境>` を作り、ユーザーを入れる
3. ネットワーク・ソース `cluster-<環境>-egress` を作る(O4)
4. ポリシー(環境のコンパートメントに置く):

```
Allow group eso-readers-prod to read secret-bundles in compartment prod where request.networkSource.name = 'cluster-prod-egress'
Allow group eso-readers-prod to read vaults in compartment prod where request.networkSource.name = 'cluster-prod-egress'
```

### 4.2 鍵の作成と登録(踏み台サーバ)

秘密鍵は画面にもファイルにも残さない。公開鍵だけを OCI に登録する。

```bash
umask 077
oc new-project oci-eso-credentials   # 初回のみ
# 秘密鍵を作り、そのまま Secret にする(ファイルは作らない)
KEY=$(openssl genrsa 2048 2>/dev/null)
FP=$(printf '%s\n' "$KEY" | openssl rsa -pubout -outform DER 2>/dev/null | openssl md5 -c | awk '{print $2}')
oc -n oci-eso-credentials create secret generic oci-eso-apikey \
  --from-file=privateKey=<(printf '%s\n' "$KEY") --from-file=fingerprint=<(printf %s "$FP")
# OCI に登録する公開鍵だけを表示する
printf '%s\n' "$KEY" | openssl rsa -pubout 2>/dev/null
unset KEY
echo "fingerprint: $FP"
```

表示された公開鍵(`-----BEGIN PUBLIC KEY-----` から `-----END PUBLIC KEY-----` まで)を、OCI コンソールのユーザー → API keys → **Add API key** → **Paste public key** に貼る。登録後に表示されるフィンガープリントが `fingerprint:` と一致することを確認する。

> 秘密鍵はシェルの変数にだけ一時的に置き、`unset` で消す。コマンドの引数や履歴には残らない。✔(8.1)
>
> 途中で接続が切れた場合は、Namespace と Secret の有無を確かめてから進める。Secret が作成済みなら、新しい鍵は作らず、Secret の秘密鍵から公開鍵を表示する(`oc get secret ... -o jsonpath='{.data.privateKey}' | base64 -d | openssl rsa -pubout`)。

### 4.3 ローテーション(止めずに入れ替える)

**新しい鍵が OCI で使えるようになるまで、時間差がある**(8.4)。本番の Secret は、新しい鍵が使えることを ESO で確かめてから切り替える。

| 順 | 作業 | 確認 |
|---|---|---|
| 1 | 4.2 と同じ方法で新しい鍵を作り、**仮の Secret** `oci-eso-apikey-next` に入れる(本番の Secret はまだ変えない) | 公開鍵とフィンガープリントが表示される |
| 2 | 新しい公開鍵を OCI に追加する(新旧どちらの鍵も登録された状態) | フィンガープリントの一致 |
| 3 | 仮の Secret を参照する**確認用の ClusterSecretStore** `oci-vault-next` を作る(`conditions` なし、内容は `oci-vault` と同じで Secret 名だけ違う) | `READY=True` になるまで待つ。`401` の間は、まだ反映されていない |
| 4 | 仮の Secret の中身を本番の Secret `oci-eso-apikey` にコピーし、仮の Secret と確認用の ClusterSecretStore を消す | — |
| 5 | ESO に読み直させる: `oc annotate clustersecretstore oci-vault force-sync=$(date +%s) --overwrite` | `oci-vault` が `READY=True`、ExternalSecret が `SecretSynced` |
| 6 | 古い API キーを OCI から削除する | 同期が続けて成功する |

- 順番を逆にする(先に古い鍵を消す)と、Secret を更新するまで同期が止まる。
- 3 を飛ばすと、OCI に反映される前に ESO が新しい鍵を使い、しばらく同期が失敗する(8.4 で実際に起きた)。失敗している間も、作成済みの Secret は残るので、アプリは止まらない。

コピーのコマンド(値は画面に出ない):

```bash
oc -n oci-eso-credentials get secret oci-eso-apikey-next -o json \
  | python3 -c 'import json,sys; s=json.load(sys.stdin); print(json.dumps({"apiVersion":"v1","kind":"Secret","metadata":{"name":"oci-eso-apikey","namespace":"oci-eso-credentials"},"type":"Opaque","data":s["data"]}))' \
  | oc apply -f -
```

### 4.4 OpenShift 側

```bash
# ClusterSecretStore(<...> を置き換える)
oc apply -f yaml/eso/oci-apikey/01-clustersecretstore.yaml
# シークレット名の決まりを強制する
oc apply -f yaml/eso/oci-apikey/02-validatingadmissionpolicy.yaml
# アプリの Namespace を使えるようにする(クラスタ管理者)
oc label namespace app-a eso.oci-vault/enabled=true
```

## 5. 対策後に残るリスク

| リスク | 内容 | 受け入れの考え方 |
|---|---|---|
| クラスタ内からの悪用 | O4 の通信元の条件は、クラスタの中から鍵を使われる場合は防げない(ESO 以外の Pod も同じ出口を通る) | K2・K5 で鍵を持ち出せる人を絞り、R4 で操作を監視する |
| クラスタ管理者 | クラスタ管理者は鍵を読める | どの方式でも、クラスタ管理者は ESO を通じてすべてのシークレットを読める。権限者の管理で対応する |
| アプリ間の分離が OCI 側にない | 分離は OpenShift 側(E1・E2)だけ。OCI の監査ログでは、どのアプリの要求かを区別できない | 厳密に分ける必要があるアプリには、別ユーザー・別 ClusterSecretStore を用意する(鍵の数が増える) |
| 長期の鍵であること | ローテーションまでの間に漏れれば、その間は使われうる | R1 の周期と R4 の監視で、使える期間と気づくまでの時間を短くする |

**他の方式との比較(被害範囲と、保守の責任)**

| | API キー(本書の対策あり) | 自作ブローカー(Workload Identity) |
|---|---|---|
| クラスタにある長期の資格情報 | API キー(単独で Vault を読める。ただし O4 で場所を限定) | OAuth クライアントのシークレット(単独では読めない) |
| アプリ間の分離 | OpenShift 側(受付ポリシー) | OCI のポリシー(SA ごと) |
| 自作のコード | **なし**(YAML と標準機能だけ) | 約 500 行の Go と、そのイメージ |
| 脆弱性への対応 | ベンダー(Red Hat、Oracle)の更新に追従するだけ | 自分たちで対応する |

## 6. 検証項目

| # | 内容 | 方法 |
|---|---|---|
| V1 ✔ | **ネットワーク・ソースの条件が API キーの呼び出しに効くか**(クラスタからは読める、踏み台サーバや手元の PC からは同じ鍵で読めない) | 4.1 のポリシーで、クラスタの ESO と、踏み台サーバの OCI CLI から同じ鍵で読む |
| V2 ✔ | 4.2 の手順で、ファイルを残さずに鍵を登録できるか | 実施後に `ls`、`history` で確認 |
| V3 ✔ | ValidatingAdmissionPolicy で、ExternalSecret の作成が想定どおり許可・拒否されるか | 3.3 の表の 3 パターンを作る |
| V4 ✔ | 4.3 のローテーションで、同期が止まらないか | 手順どおりに入れ替え、ExternalSecret の状態と ESO のログを見る |
| V5 ✔ | ClusterSecretStore の `conditions` で、ラベルのない Namespace から使えないか | ラベルなしの Namespace で ExternalSecret を作る |
| V6 | 監査ログの監視(R4・K5)の仕組み([oci-apikey-monitoring.md](oci-apikey-monitoring.md)) | 設計して、テスト用の操作で通知が来るか確認する |

## 8. 検証結果(2026-12-17、社内検証環境)

> **社内検証環境の VCN 設定での結果。** お客さまの環境では、ワーカーノードから OCI のサービスへの経路(サービス・ゲートウェイか NAT ゲートウェイか、サブネットの構成)を、ネットワークの担当者に確認する必要がある。
>
> 公開リポジトリのため、OCID などは `<...>` に置き換えている。

**作成したもの**

| 場所 | リソース | 内容 |
|---|---|---|
| OCI | ユーザー `eso-reader-test`(Default ドメイン) | capabilities は API keys のみ |
| OCI | グループ `eso-readers-test` | 上のユーザーだけ |
| OCI | ポリシー `eso-apikey-test-policy`(コンパートメント `tpn`) | `read secret-bundles`(`target.secret.name = 'eso-demo-password'`)と `read vaults`。段階 2 で通信元の条件を追加 |
| OCI | ネットワーク・ソース `cluster-test-egress` | VCN `<vcn_ocid>`、IP の範囲 `10.0.16.0/20`(OpenShift のワーカーのサブネット) |
| クラスタ | Namespace `oci-eso-credentials`、Secret `oci-eso-apikey` | 鍵の置き場所 |
| クラスタ | ClusterSecretStore `oci-vault` | `01-clustersecretstore.yaml` と同じ内容 |
| クラスタ | Namespace `apikey-test`、ExternalSecret `eso-demo-password` | 確認用 |

### 8.1 段階 1: 鍵の登録と同期(通信元の条件なし)

| 確認 | 結果 |
|---|---|
| V2: ファイルを残さずに鍵を登録 | ✔ 作成時のフィンガープリントと、OCI に表示されたものが一致。作業フォルダは空、Secret のキーは `fingerprint` と `privateKey` の 2 つ |
| ClusterSecretStore | ✔ `Valid` / `READY=True`(`store validated`) |
| V5: ラベルのない Namespace | ✔ `SecretSyncedError`。ESO のログは `using cluster store "oci-vault" is not allowed from namespace "apikey-test": denied by spec.condition` |
| ラベルを付けたあと | ✔ `SecretSynced`、値の長さ 20 |
| 同じ鍵を踏み台サーバ(`10.0.6.126`、public サブネット)の OCI CLI で使う | **読めた(長さ 20)** ← 通信元の条件がないと、漏れた鍵はどこからでも使える |

### 8.2 段階 2: 通信元の条件(V1)

ワーカーノードのサブネットのルート表は、`All NRT Services In Oracle Services Network` → サービス・ゲートウェイ、`0.0.0.0/0` → NAT ゲートウェイ。OCI のサービスへの通信はサービス・ゲートウェイを通るため、ネットワーク・ソースはパブリック IP ではなく **VCN + ワーカーのサブネット**で指定した。

```
Allow group eso-readers-test to read secret-bundles in compartment tpn where all { target.secret.name = 'eso-demo-password', request.networkSource.name = 'cluster-test-egress' }
Allow group eso-readers-test to read vaults in compartment tpn where request.networkSource.name = 'cluster-test-egress'
```

| 読み取り元 | 結果 |
|---|---|
| ESO(ワーカーノード `10.0.20.165`、`10.0.24.0`) | ✔ ClusterSecretStore は `Valid`、ExternalSecret は `SecretSynced` のまま(強制的に同期し直して確認) |
| 踏み台サーバの OCI CLI(同じ鍵) | ✔ **`NotAuthorizedOrNotFound`(404)で拒否** |

**V1 の結論: 通信元の条件で、漏れた API キーをクラスタの外から使えないようにできる。** ESO から Vault への通信がサービス・ゲートウェイを通り、OCI からは VCN のプライベート IP に見えることも確認できた。

### 8.3 受付ポリシー(V3)

`02-validatingadmissionpolicy.yaml` を適用した。型チェックの警告はなし(`typeChecking: {}`)。確認は `oc apply --dry-run=server`(受付ポリシーの判定まで行い、リソースは作らない)で行った。

| # | 試したこと(Namespace `apikey-test`) | 結果 |
|---|---|---|
| 1 | シークレット名 `apikey-test-demo` | ✔ 許可(`created (server dry run)`) |
| 2 | シークレット名 `eso-demo-password` | ✔ 拒否(`OCI Vault secret names must start with apikey-test- ...`) |
| 3 | `dataFrom.find`(正規表現でまとめて取得) | ✔ 拒否(同上) |
| 4 | 既存の `eso-demo-password` に `force-sync` の注釈を付ける(`spec` は変えない) | ✔ 許可。同期も `SecretSynced` のまま |

4 は、`matchConditions` で「`spec` の作成・変更時だけ判定する」ようにした効果。これがないと、名前の決まりに合わない既存の ExternalSecret は、注釈を付けることもできなくなる。

**注意:** 受付ポリシーは、既存の ExternalSecret を遡って拒否しない。導入前に作られた、決まりに合わない ExternalSecret は同期を続けるので、導入時に一覧で確認する(例: `oc get externalsecret -A -o json` で、`oci-vault` を使い、名前が Namespace 名で始まらないものを探す)。

### 8.4 ローテーション(V4)

当初の 4.3 の手順を改め、新しい鍵をいったん仮の Secret に置いてから切り替えた。

| 順 | 作業 | 結果 |
|---|---|---|
| 1 | 新しい鍵を仮の Secret `oci-eso-apikey-next` に作成 | ✔ |
| 2 | 新しい公開鍵を OCI に追加(05:18:55 UTC) | ✔ フィンガープリント一致。API キーは 2 つ |
| 3 | 本番の Secret を新しい鍵に切り替え、すぐに ESO に読み直させた | **✘ `InvalidProviderConfig`。ESO のログは `KmsVault service failed to GetVault, HTTP status code 401`** |
| 4 | 古い API キーを OCI から削除 | ✔ |
| 5 | 約 20 分後に ESO に読み直させた | ✔ `Valid` / `SecretSynced`。新しい鍵だけで同期できた |
| 5 | 古い鍵で踏み台サーバから読む | `NotAuthorizedOrNotFound`(**404**)。想定は `NotAuthenticated`(401) |
| — | OCI コンソールの API キー一覧 | ✔ 新しい鍵 1 つだけ |

**わかったこと**

- **新しい API キーは、追加してすぐには使えない。** 3 の 401 は、追加から数分以内に新しい鍵で認証したため(推定。新しい鍵自体は 5 で正常に使えた)。4.3 に、ESO で新しい鍵を確かめてから切り替える手順(確認用の ClusterSecretStore)を加えた。
- **削除した API キーも、すぐには無効にならない可能性がある。** 5 の 404 は「認証は通り、ポリシー(通信元の条件)で拒否された」ことを示す。鍵が無効なら 401 になるはずなので、削除の直後はまだ認証に使えていたと考えられる(推定)。古い鍵は 5 で消したため、再確認はできていない。**漏えい時に鍵を削除しても、反映までの間は O4 の通信元の条件が守りになる。**
- 3 で同期が失敗している間も、作成済みの Secret は残り、アプリには影響しない。

## 7. 決めること

| # | 事項 | 案 |
|---|---|---|
| D1 | ローテーションの周期 | 90 日(お客さまのセキュリティ基準に合わせる) |
| D2 | シークレット名の決まり | `<Namespace>-<名前>`(README 6.3 の案 a) |
| D3 | 監視の通知先と対応手順 | 誰が受けて、どこまでを何分以内に行うか |
| D4 | 厳密に分けるアプリの扱い | 別ユーザー・別 ClusterSecretStore にするかどうか |
| D5 | ExternalSecret の `refreshInterval` | Vault の値を変えてから Secret に反映されるまでの最大時間。短いほど反映が早いが、OCI の API の呼び出しが増える。検証は 1 時間。急ぐときは `force-sync` の注釈で個別に読み直す |
