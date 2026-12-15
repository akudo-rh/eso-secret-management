# OCI Workload Identity ブローカー: 再構築・片付け手順

[oci-wi-broker.md](oci-wi-broker.md) の構成(ESO の Webhook プロバイダー + 自作ブローカー)を、**最初から作り直す**ときと、**全部片付ける**ときの手順。検証(2026-12-15)で実際に通った手順を、コピーして貼るだけで進められる形にまとめた。

- 作業場所: **OCI コンソール**(ブラウザ)と、`oc` でクラスタ管理者としてログインした**踏み台サーバ**
- 踏み台サーバに必要なもの: `oc`、`openssl`、`python3`、`curl`、このリポジトリ(`git clone` か GitHub の tar.gz)。OCI CLI と API キーは不要
- 所要時間の目安: 構築 30〜40 分(ビルドを含む)、片付け 10 分
- OCI とクラスタの変更を含む。**各手順の前に、関係者の承認を取ってから実行する**

## 0. 用意する値

| 値 | 例 | 調べ方 |
|---|---|---|
| リージョン | `ap-tokyo-1` | Vault の詳細画面 |
| ドメイン URL | `https://idcs-xxxx.identity.oraclecloud.com` | ≡ → Identity & Security → Domains → 対象ドメイン → 「Domain URL」。**末尾の `:443` は付けない** |
| ドメインの OCID | `ocid1.domain.oc1..xxxx` | 同じ画面の「OCID」 |
| Vault の OCID | `ocid1.vault.oc1.ap-tokyo-1.xxxx` | ≡ → Identity & Security → Vault → 対象の Vault |
| コンパートメント名 | `tpn` | Vault があるコンパートメント |
| OAuth クライアントの ID とシークレット | — | 2.1 で作る。**シークレットはチャットやファイルに書かない** |

## 1. 全体の流れ

| # | どこで | やること | 変更先 |
|---|---|---|---|
| 2.1 | OCI コンソール | OAuth クライアントを作って有効化 | OCI |
| 2.2 | 踏み台サーバ | 信頼設定(Identity Propagation Trust)を作る | OCI |
| 2.3 | OCI コンソール | ポリシーを作る(Namespace ごとに 1 行) | OCI |
| 2.4 | 踏み台サーバ | `deploy.sh` でブローカーと ClusterSecretStore を作る | クラスタ |
| 2.5 | 踏み台サーバ | ExternalSecret を 1 つ作って確認 | クラスタ |

使うスクリプト(すべて `tools/oci-wi-broker/scripts/`):

| スクリプト | 内容 | 変更 |
|---|---|---|
| `trust-request.sh` | クラスタの発行者と署名鍵を読み、信頼設定の `request.json` を出力 | なし(読むだけ) |
| `deploy.sh` | ビルド、デプロイ、ESO の通信許可、ClusterSecretStore | クラスタ(実行前に内容を表示して確認を求める) |
| `cleanup.sh` | `deploy.sh` で作ったものを逆順に削除 | クラスタ(同上) |

## 2. 構築

### 2.1 OAuth クライアント(OCI コンソール)

1. ≡ → **Identity & Security** → **Domains** → 対象のドメイン(例: Default)→ **Integrated applications** → **Add application**
2. **Confidential Application** を選び、名前(例: `oci-wi-broker-client`)を入れて次へ
3. **OAuth configuration** で次のように設定して作成する

   | 項目 | 設定 |
   |---|---|
   | Client configuration | Configure this application as a client now |
   | Allowed grant types | **Client credentials だけ**にチェック(「Token exchange」は一覧にないが、これで交換できる) |
   | Token issuance policy / App roles | 何も追加しない |

4. **Activate を押す。** 作成直後は Inactive で、そのままだとトークン交換が HTTP 401 `invalid_client` になる
5. 画面の **Client ID** を控える。**Client secret** は 2.4 で入力するまで画面で表示するだけにして、どこにも貼らない

### 2.2 信頼設定(踏み台サーバ + OCI コンソール)

信頼設定は画面から作れないため、ドメイン管理者のアクセストークンで API を呼ぶ。

**① `request.json` を作る**(クラスタは変更しない)

```bash
cd <リポジトリの場所>
tools/oci-wi-broker/scripts/trust-request.sh <Client ID> > request.json
```

画面に `issuer=https://kubernetes.default.svc kid=... key_bits=4096` のように出れば OK。中身は、クラスタの発行者、いまの署名鍵(PEM)、Client ID を入れた信頼設定。

**② ドメイン管理者のアクセストークンを取る**(OCI コンソール)

右上のプロフィール → **My profile** → **Tokens and keys** → **My access tokens** → **Invokes identity domain APIs**、役割 **Identity Domain Administrator**、有効期限 60 分 → ダウンロード(`tokens.tok`)。踏み台サーバに `scp` で送る(例: `scp -i <鍵> tokens.tok opc@<踏み台>:~/token.tok`)。

**③ 信頼設定を作る**

```bash
DOMAIN_URL=https://idcs-xxxx.identity.oraclecloud.com
curl -sS -o trust-response.json -w 'HTTP %{http_code}\n' -X POST "$DOMAIN_URL/admin/v1/IdentityPropagationTrusts" \
  -H "Authorization: Bearer $(cat ~/token.tok)" -H 'Content-Type: application/scim+json' --data-binary @request.json
python3 -c 'import json; r=json.load(open("trust-response.json")); print(r.get("id"), r.get("name"))'
```

`HTTP 201` と、信頼設定の ID と名前が出れば成功。**ID は片付けで使うので控える。**

**④ アクセストークンを消す**(ローカル PC と踏み台サーバの両方)

```bash
rm -f ~/token.tok
```

### 2.3 ポリシー(OCI コンソール)

≡ → **Identity & Security** → **Policies** → Vault のコンパートメントで **Create Policy**(手動エディタ)。ExternalSecret を使う Namespace ごとに 1 行書く。

```
Allow any-user to read secret-bundles in compartment <コンパートメント名> where all { target.secret.name = '<シークレット名>', request.principal.type = 'identityfederateddomainapp', request.principal.name = 'system:serviceaccount:<Namespace>:default', request.principal.domain.id = '<ドメインの OCID>', request.principal.ext_iss = 'https://kubernetes.default.svc' }
```

- 1 行に収める(途中で改行しない)
- 行の順番は関係ない。どれか 1 行に合えば読める
- `<Namespace>:default` の `default` は、各 Namespace に最初からある SA。ブローカーがこの SA として OCI に入る

### 2.4 ブローカーと ClusterSecretStore(踏み台サーバ)

```bash
cd <リポジトリの場所>
export OCI_REGION=ap-tokyo-1
export OCI_DOMAIN_URL=https://idcs-xxxx.identity.oraclecloud.com
export OCI_VAULT_ID=ocid1.vault.oc1.ap-tokyo-1.xxxx
tools/oci-wi-broker/scripts/deploy.sh
```

1. 変更内容が表示されるので、確認して `y`
2. `OAuth client ID:` と `OAuth client secret:` を聞かれたら入力する(シークレットは画面に出ない)
3. ビルド(数分)→ デプロイ → ESO の通信許可 → ClusterSecretStore の順に進み、最後に `READY` が `True` で `done` と出れば完了

もう一度実行しても壊れない(既存の Secret はそのまま使い、他は適用し直す)。

`deploy.sh` が行うこと:

| # | 内容 |
|---|---|
| 1 | `01-namespace-rbac.yaml`(Namespace `oci-wi-broker`、SA、`default` SA のトークンだけ作れる ClusterRole) |
| 2 | Secret `oci-wi-broker-oauth`(入力した ID とシークレット)と `oci-wi-broker-auth`(ESO と共有するトークン。**末尾に改行を入れない**) |
| 3 | `03-build.yaml` を適用し、`tools/oci-wi-broker` をクラスタ内でビルド |
| 4 | `05-service-networkpolicy.yaml` と、値を入れた `04-deployment.yaml` |
| 5 | `ExternalSecretsConfig` の `controllerConfig.networkPolicies` に `allow-oci-wi-broker-egress`(ESO → `oci-wi-broker` の TCP 8443)を追加 |
| 6 | `06-clustersecretstore.yaml` を適用し、`READY` になるまで待つ |

### 2.5 動作確認(踏み台サーバ)

2.3 のポリシーに書いた Namespace で、ExternalSecret を 1 つ作る。

```bash
NS=<Namespace>; NAME=<シークレット名>
sed -e "s/<TARGET_SECRET>/$NAME/g" -e "s/<TARGET_NAMESPACE>/$NS/" -e 's/<SECRET_KEY>/value/' -e "s/<REMOTE_SECRET_NAME>/$NAME/" \
  yaml/eso/oci-wi-broker/07-externalsecret.yaml | oc apply -f -
sleep 20
oc -n $NS get externalsecret $NAME
oc -n $NS get secret $NAME -o jsonpath='{.data.value}' | base64 -d | wc -c   # 値は出さず、長さだけ
oc -n oci-wi-broker logs deploy/oci-wi-broker --tail=5
```

`SecretSynced` / `True`、長さが OCI 側の値と同じ、ブローカーのログに `"status":200` が出れば成功。

## 3. Namespace を追加するとき

| 作業 | 必要か |
|---|---|
| 2.3 のポリシーに 1 行追加 | **必要** |
| ExternalSecret を作る(アプリ側) | 必要 |
| SA、SecretStore、ブローカー、ネットワーク設定 | **不要** |

ポリシーに書いていない Namespace からは、ExternalSecret を書いても読めない(ブローカーのログは `"status":404`)。

## 4. うまくいかないとき

ExternalSecret の状態は `could not get secret data from provider` としか出ないことが多い。原因は **ESO 本体のログ**と**ブローカーのログ**で見る。

```bash
oc -n external-secrets logs -l app.kubernetes.io/name=external-secrets --since=30m --tail=-1 | grep -iE '<シークレット名>|oci-wi-broker' | tail -5
oc -n oci-wi-broker logs deploy/oci-wi-broker --tail=20
```

| 症状 | 原因 | 対処 |
|---|---|---|
| ClusterSecretStore が `False`、ESO のログに `dial tcp ...:443: i/o timeout` | ESO から 8443 番への通信が許可されていない | `oc get externalsecretsconfigs cluster -o jsonpath='{.spec.controllerConfig.networkPolicies}'` に `allow-oci-wi-broker-egress` があるか確認。なければ `deploy.sh` を再実行 |
| ESO のログに `invalid header field value for "Authorization"` | 共有トークンの末尾に改行がある | `oc -n oci-wi-broker delete secret oci-wi-broker-auth` → `deploy.sh` を再実行 → `oc -n oci-wi-broker rollout restart deploy/oci-wi-broker` |
| ブローカーのログに `"msg":"request"` の行がない | リクエストがブローカーに届いていない | ESO のログを見る(上の 2 行) |
| ブローカーのログが `"status":502`、`invalid_client` | OAuth クライアントが Inactive、または ID・シークレットの誤り | 2.1 の Activate を確認。Secret を作り直すときは `oc -n oci-wi-broker delete secret oci-wi-broker-oauth` → `deploy.sh` → `rollout restart` |
| ブローカーのログが `"status":502`、交換のエラー(上記以外) | 信頼設定の鍵・Client ID・発行者が合っていない | 5.2 で信頼設定を消し、2.2 で作り直す(クラスタの署名鍵が変わった場合も同じ) |
| ブローカーのログが `"status":404` | ポリシーにその Namespace の行がない、またはシークレット名の誤り | 2.3 の行を確認 |
| ブローカーのログが `"status":403` | Namespace が対象外(`default`、`openshift-*`、`kube-*` は拒否) | 別の Namespace を使う |
| ブローカーのログに `http: TLS handshake error ... EOF` | ClusterSecretStore の接続確認(接続してすぐ切る) | 問題ない |

## 5. 片付け

**クラスタ → OCI → 踏み台サーバ**の順に消す。

### 5.1 クラスタ(踏み台サーバ)

```bash
cd <リポジトリの場所>
tools/oci-wi-broker/scripts/cleanup.sh <確認用に作った Namespace ...>
```

例: `tools/oci-wi-broker/scripts/cleanup.sh wi-test wi-test-b`。引数を付けなければ、アプリの Namespace は消さない。削除する内容が表示されるので、確認して `y`。

| # | 削除するもの |
|---|---|
| 1 | 引数で指定した Namespace(中の ExternalSecret と Secret も消える) |
| 2 | ClusterSecretStore `oci-wi-broker` |
| 3 | `ExternalSecretsConfig` の `allow-oci-wi-broker-egress`(他の許可は残す) |
| 4 | Namespace `oci-wi-broker`(ブローカー、ビルド、Secret) |
| 5 | ClusterRole / ClusterRoleBinding `oci-wi-broker-token-creator` |

最後に `external-secrets` の NetworkPolicy の一覧が出る。`oci-wi-broker` 向けの許可が残っていないことを確認する(残っていれば Operator が消していないので、名前を確認して `oc -n external-secrets delete networkpolicy <名前>`)。

`default`、`openshift-*`、`kube-*`、`external-secrets`、`oci-wi-broker` を引数に渡すと、何も消さずに止まる。

### 5.2 OCI

| # | 削除するもの | 方法 |
|---|---|---|
| 1 | ポリシー | ≡ → Identity & Security → Policies → 対象のポリシー → **Delete**(他の用途の行が同じポリシーにあれば、その行だけ消す) |
| 2 | 信頼設定 | 下のコマンド(2.2 の ② と同じ方法でアクセストークンを取る) |
| 3 | OAuth クライアント | Domains → 対象ドメイン → Integrated applications → 対象 → **Deactivate** → **Delete** |

信頼設定の削除(ID が分からないときは、先に一覧を出す):

```bash
DOMAIN_URL=https://idcs-xxxx.identity.oraclecloud.com
curl -sS "$DOMAIN_URL/admin/v1/IdentityPropagationTrusts?attributes=name" -H "Authorization: Bearer $(cat ~/token.tok)" \
  | python3 -c 'import json,sys; [print(r["id"], r.get("name")) for r in json.load(sys.stdin).get("Resources", [])]'
curl -sS -o /dev/null -w 'HTTP %{http_code}\n' -X DELETE "$DOMAIN_URL/admin/v1/IdentityPropagationTrusts/<信頼設定の ID>" \
  -H "Authorization: Bearer $(cat ~/token.tok)"
rm -f ~/token.tok
```

`HTTP 204` なら削除できている(SCIM の標準の動作。△ 一覧と削除は検証では未実施)。

### 5.3 踏み台サーバ

```bash
rm -f request.json trust-response.json ~/token.tok
```

検証で作った作業フォルダ(鍵、RPST、OCI CLI の設定など)があれば、フォルダごと消す(例: `rm -rf ~/eso/wi-test`)。

## 6. 注意

- **クラスタの SA の署名鍵が変わると、信頼設定を作り直す必要がある。** 信頼設定には、作成時の署名鍵を 1 つだけ登録している(`trust-request.sh` が出す `kid`)。鍵が変わると交換が失敗するので、4 の表のとおり作り直す
- **同じドメインに複数のクラスタを登録しない。** OpenShift の発行者は全クラスタで `https://kubernetes.default.svc` なので、ポリシーでクラスタを見分けられない([oci-workload-identity.md](oci-workload-identity.md) 8.4)
- この構成は Red Hat のサポート対象外(OCI Vault 自体が対象外)。ブローカーは自前で保守する
