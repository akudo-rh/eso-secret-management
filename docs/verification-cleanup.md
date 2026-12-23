# 検証で作ったリソースの片付け手順

OCI Vault の認証方式の検証(2026-12-14〜17)で作ったリソースを、OpenShift と OCI の両方から片付ける手順。方針は「① API キー方式」に戻すと決めたので、② Instance Principal と ③ Workload Identity の検証で作ったもの、および以前の API キー方式の検証の残りを消す。

- 状態: **手順の案(2026-12-17)。まだ何も削除していない。** 実行する前に、残すものを決めて承認を取る(0 章)
- 対象: 社内検証環境(OpenShift on OCI)
- 進め方: **棚卸し(読むだけ) → クラスタ → OCI → 踏み台サーバ → 確認**の順。先にクラスタ側で使うのをやめてから OCI 側の鍵や権限を消すと、ESO のエラーが出続けない

## 0. 決めること

| # | 決めること | 案 |
|---|---|---|
| K1 | ① API キー方式の構成(下の表の「残す」)を残すか | **残す。** 通知の検証(監視の C2・C4)がまだ残っているため。検証が終わったら 6 章で消す |
| K2 | OCI Vault と、その暗号鍵を残すか | **残す。** ① の検証で使う。消す場合は、削除までに待ち期間がある(OCI の仕様) |
| K3 | Vault の中の、検証用のシークレットを消すか | 使っていないものだけ消す。どれを使っていないかは 1.2 の棚卸しで決める |

**費用について:** OCI の IAM(ユーザー、グループ、ポリシー、ネットワーク・ソース)や、クラスタ内の Namespace・Secret などは、それ自体にはほぼ費用がかからない。費用の大部分は、クラスタのノード(コンピュート)・ストレージ・ロードバランサーなどのインフラにかかる。この片付けの主な効果は、**使っていない鍵と権限をなくすこと**と、ESO のエラーログを止めることになる。費用を下げるには、ノードの数や停止スケジュールも合わせて見直す。△(費用の内訳は、OCI の Cost Analysis で確認する)

**残すもの(K1・K2 が「残す」の場合)**

| 場所 | リソース | 用途 |
|---|---|---|
| OCI | ユーザー `eso-reader-test`、グループ `eso-readers-test`、ポリシー `eso-apikey-test-policy`、ネットワーク・ソース `cluster-test-egress` | ① の構成 |
| OCI | Vault・暗号鍵・シークレット `eso-demo-password` | ① の確認用 |
| クラスタ | ESO(Operator と `ExternalSecretsConfig`) | 共通 |
| クラスタ | Namespace `oci-eso-credentials`(Secret `oci-eso-apikey`)、ClusterSecretStore `oci-vault`、ValidatingAdmissionPolicy と Binding `oci-vault-secret-name-prefix`、Namespace `apikey-test` | ① の構成と確認用 |
| 踏み台サーバ | `~/eso/apikey-test` | ① の YAML |

**消すもの(一覧)**

| # | 場所 | リソース | 何の検証の残りか |
|---|---|---|---|
| C1 | クラスタ | Namespace `wi-test`、`wi-test-b`(SecretStore `oci-wi-test` を含む) | ③ Workload Identity |
| C2 | クラスタ | ブローカー一式(Namespace `oci-wi-broker`、ClusterSecretStore `oci-wi-broker`、`ExternalSecretsConfig` の egress の許可、ClusterRole・ClusterRoleBinding) | ③(自作ブローカー) |
| C3 | クラスタ | Namespace `eso-test`(SecretStore `oci-vault`・`oci-vault-store`、ExternalSecret、Secret `oci-credentials`) | 以前の API キー方式の検証と、② Instance Principal |
| C4 | クラスタ | Namespace `eso-test2`(SecretStore `oci-secret-store`、Secret `oci-vault-auth`) | 以前の API キー方式の検証 |
| C5 | クラスタ | ClusterSecretStore `oci-vault-apikey`、Secret `external-secrets/oci-credentials-eso-user1` | 以前の API キー方式の検証 |
| C6 | クラスタ | ESO のコントローラへの SCC `hostnetwork-v2` の付与(残っていれば) | ② Instance Principal |
| O1 | OCI | 個人のユーザーの API キー(フィンガープリント `51:2b:…`) | 以前の API キー方式の検証。C3・C4 の Secret に秘密鍵が入っていた |
| O2 | OCI | ユーザー `eso-user1` の API キー(`d7:a7:…`)、ユーザー本体、そのグループとポリシー | 以前の API キー方式の検証。C5 の Secret に秘密鍵が入っていた |
| O3 | OCI | ③ のポリシー(`any-user` と `identityfederateddomainapp` を含む行)、信頼設定、OAuth クライアント | ③ Workload Identity |
| O4 | OCI | ② の動的グループと、そのポリシー(`Allow dynamic-group` の行) | ② Instance Principal |
| O5 | OCI | Vault の検証用のシークレットのうち、使っていないもの(K3) | 各検証 |
| B1 | 踏み台サーバ | `~/eso/wi-test`、`request.json`、`trust-response.json`、`~/token.tok` | ③ |

## 1. 棚卸し(読むだけ。何も変えない)

### 1.1 クラスタ(踏み台サーバ)

```bash
# ストアと ExternalSecret の一覧
oc get clustersecretstore
oc get secretstore,externalsecret -A

# 消す予定の Namespace があるか
oc get ns wi-test wi-test-b oci-wi-broker eso-test eso-test2 --ignore-not-found

# C5 の Secret
oc -n external-secrets get secret oci-credentials-eso-user1 --ignore-not-found

# C6: SCC hostnetwork-v2 を使える相手(external-secrets の SA が出なければ C6 は不要)
oc get clusterrolebinding system:openshift:scc:hostnetwork-v2 -o jsonpath='{.subjects}{"\n"}' 2>/dev/null

# ESO のコントローラが hostNetwork になっていないか(空なら正常)
oc -n external-secrets get deploy external-secrets -o jsonpath='{.spec.template.spec.hostNetwork}{"\n"}'

# ExternalSecretsConfig の egress の許可の名前
oc get externalsecretsconfig cluster -o jsonpath='{range .spec.controllerConfig.networkPolicies[*]}{.name}{"\n"}{end}'
```

確認すること:

- 1 つ目と 2 つ目の結果に、「残すもの」以外のストアがあれば、そのストアが C1〜C5 のどれかに入っているか
- ExternalSecret で「消すもの」のストアを使っているものが、検証用だけか(業務で使っているものがないか)

### 1.2 OCI(OCI コンソール)

| # | 見る場所 | 確認すること |
|---|---|---|
| 1 | Identity & Security → Domains → Default → Users → 自分のユーザー → API keys | `51:2b:…` 以外の鍵があるか。`51:2b:…` を、手元の PC の OCI CLI などで使っていないか |
| 2 | 同 → Users → `eso-user1` → API keys / Groups | 鍵が `d7:a7:…` だけか。所属するグループの名前 |
| 3 | Identity & Security → Policies(コンパートメント `tpn` と、ルート) | 次を含む行がどのポリシーにあるか: `eso-user1` のグループ、`any-user`(③)、`dynamic-group`(②)。**同じポリシーに他の用途の行がないか** |
| 4 | Identity & Security → Domains → Default → Dynamic groups | ② で作った動的グループの名前 |
| 5 | 同 → Integrated applications | ③ で作った OAuth クライアントの名前 |
| 6 | Vault → 対象の Vault → Secrets | シークレットの一覧。`eso-demo-password` 以外で、使っていないもの(K3) |
| 7 | Observability & Management → Logging → Search(または Audit) | 下のクエリで、直近 1 日に Vault を読んでいるユーザー。**`eso-reader-test` と `vaultsecret/` 以外がいれば、それを使う設定がまだ残っている** |

```
search "<テナンシの OCID>/_Audit_Include_Subcompartment"
  | where data.eventName = 'GetSecretBundleByName' or data.eventName = 'GetSecretBundle' or data.eventName = 'GetVault'
  | summarize count() by data.identity.principalName, data.identity.ipAddress
```

## 2. クラスタ(踏み台サーバ)

**承認を取ってから実行する。** 上から順に実行する。

```bash
cd <リポジトリの場所>

# C1・C2: ③ のブローカー一式と、確認用の Namespace
#   削除するものが表示されるので、確認して y
tools/oci-wi-broker/scripts/cleanup.sh wi-test wi-test-b

# C3・C4: 以前の検証の Namespace(中の SecretStore・ExternalSecret・Secret も消える)
oc delete namespace eso-test eso-test2 --ignore-not-found

# C5: 以前の検証の ClusterSecretStore と、その秘密鍵の Secret
oc delete clustersecretstore oci-vault-apikey --ignore-not-found
oc -n external-secrets delete secret oci-credentials-eso-user1 --ignore-not-found

# C6: 1.1 で external-secrets の SA が出た場合だけ
oc adm policy remove-scc-from-user hostnetwork-v2 -z external-secrets -n external-secrets
```

`cleanup.sh` の詳細は [oci-wi-broker-rebuild.md](oci-wi-broker-rebuild.md) の 5.1。

確認:

```bash
oc get clustersecretstore                 # 「残すもの」の oci-vault だけ
oc get secretstore,externalsecret -A      # apikey-test のものだけ
oc -n external-secrets logs deploy/external-secrets --since=10m | grep -ci error   # 0 に近いこと
```

## 3. OCI(OCI コンソール)

**承認を取ってから実行する。** 2 章が終わってから行う(先に消すと、クラスタに残った設定が 401 や 404 を出し続ける)。

| # | 削除するもの | 方法 |
|---|---|---|
| O1 | 個人のユーザーの API キー `51:2b:…` | Domains → Default → Users → 自分のユーザー → API keys → 対象の **⋮** → **Delete** |
| O2 | `eso-user1` の API キー → グループとポリシーの行 → ユーザー | API keys → **Delete**。1.2 の 3 で見つけたポリシーの行を消す(ポリシーに他の行がなければポリシーごと **Delete**)。グループを **Delete**。最後にユーザーを **Delete** |
| O3 | ③ のポリシー、信頼設定、OAuth クライアント | [oci-wi-broker-rebuild.md](oci-wi-broker-rebuild.md) の 5.2 のとおり |
| O4 | ② の動的グループとポリシーの行 | Policies → 対象 → `dynamic-group` の行を消す(他の行がなければポリシーごと)。Domains → Default → Dynamic groups → 対象 → **Delete** |
| O5 | 使っていない検証用のシークレット(K3) | Vault → Secrets → 対象 → **Delete**。削除は予約になり、待ち期間のあとに消える(OCI の仕様) |

注意:

- **ポリシーは行単位で確かめる。** 1 つのポリシーに、残すものの行(`eso-readers-test` など)が混ざっている場合は、その行を残す
- **API キーを消しても、しばらくは使える可能性がある。** 検証では、削除直後の古い鍵の要求が、401 ではなく 404 になった([oci-apikey-hardening.md](oci-apikey-hardening.md) の 8.4)。社内検証環境のクラスタは外部とつながっていないので、待ち期間のリスクは小さい
- 信頼設定の ID は、[oci-wi-broker-rebuild.md](oci-wi-broker-rebuild.md) の 5.2 の一覧のコマンドで調べる

## 4. 踏み台サーバ

```bash
rm -rf ~/eso/wi-test
rm -f request.json trust-response.json ~/token.tok
```

`~/eso/apikey-test` は、① を残す間は消さない。

## 5. 確認

| # | 確認 | 期待する結果 |
|---|---|---|
| 1 | 2 章の確認コマンド | 残すものだけが残っている。ESO のエラーログがほぼない |
| 2 | `oc get externalsecret -n apikey-test` | `eso-demo-password` が `SecretSynced` のまま(① が壊れていない) |
| 3 | 1.2 の 7 のクエリ(片付けの翌日) | Vault を読んでいるのが `eso-reader-test` と `vaultsecret/` だけ([oci-apikey-monitoring.md](oci-apikey-monitoring.md) の M8) |
| 4 | Users → `eso-user1` | 存在しない |
| 5 | 自分のユーザー → API keys | `51:2b:…` がない |

## 6. ① も片付けるとき(通知の検証が終わったあと)

```bash
# クラスタ
oc delete namespace apikey-test oci-eso-credentials --ignore-not-found
oc delete clustersecretstore oci-vault --ignore-not-found
oc delete validatingadmissionpolicybinding,validatingadmissionpolicy oci-vault-secret-name-prefix --ignore-not-found
# 踏み台サーバ
rm -rf ~/eso/apikey-test
```

OCI: ユーザー `eso-reader-test` の API キー → ポリシー `eso-apikey-test-policy` → ネットワーク・ソース `cluster-test-egress` → グループ `eso-readers-test` → ユーザー `eso-reader-test` の順に消す。Vault と暗号鍵も不要なら、削除を予約する(待ち期間がある)。
