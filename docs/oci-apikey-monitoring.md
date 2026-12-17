# OCI Vault: API キー方式の監視の設計(V6)

[oci-apikey-hardening.md](oci-apikey-hardening.md) の R4(使われ方の監視)と K5(Secret を読んだ記録)を具体化した設計案。**鍵が漏れた・悪用された・同期が止まったことに、どれだけ早く気づけるか**を扱う。

- 状態: **設計案(2026-12-17)**。✔ 以外は未検証
- 確度の凡例: **✔** 検証済み・仕様で確認 / **△** 推定(要検証) / **？** 未確認

## 1. 何に気づきたいか

予防の対策(通信元の条件、受付ポリシーなど)をすり抜けた場合や、設定ミスに気づくための監視。

| # | 気づきたいこと | 例 | 重要度 |
|---|---|---|---|
| M1 | **ESO 専用ユーザーが、クラスタ以外の場所から使われた** | 漏れた鍵が外で使われた(通信元の条件で 404 になっていても、試みがあったこと自体が漏えいの証拠) | 高 |
| M2 | **ESO 専用ユーザーが、想定外の操作をした** | シークレットの一覧、作成、削除、他のサービスの API | 高 |
| M3 | ESO 専用ユーザーの認証失敗(401) | 鍵の入れ替えミス、削除された鍵の使用 | 中 |
| M4 | **ESO 専用ユーザー・グループ・ポリシー・ネットワーク・ソースの変更** | 鍵の追加、権限の拡大、通信元の条件の削除 | 高 |
| M5 | 古い鍵が残っている | ローテーションの期限切れ | 中 |
| M6 | **クラスタ内で鍵の Secret を読んだ人がいる** | `oci-eso-credentials` の Secret を ESO 以外が取得 | 高 |
| M7 | ESO の同期が止まっている | ローテーション失敗、ポリシーの誤り | 中 |

## 2. 使う仕組み

| 仕組み | 製品 | 使い方 | 確度 |
|---|---|---|---|
| **OCI Audit** | OCI 標準(追加費用なし、既定で有効、保持期間 365 日) | OCI の API の呼び出しが、呼び出したユーザー、IP、操作、結果とともに記録される | ✔(仕様) / △(Vault の読み取りと、拒否された要求も記録されるか。6 章の C1) |
| OCI Logging の検索 | OCI 標準 | 監査ログを条件で検索する(`_Audit` ロググループ) | ✔(仕様) |
| **Connector Hub + Notifications** | OCI 標準 | 監査ログのうち条件に合うものを、通知のトピック(メールなど)に送る | △(6 章の C2) |
| Cloud Guard | OCI 標準 | 古い API キーなどを検出するルールがある | △ |
| OpenShift の監査ログ | OpenShift 標準 | Kubernetes の API の呼び出し(Secret の取得など)を記録する。既定のプロファイルでメタデータが記録される | ✔(仕様) / △(転送と通知の仕組み) |
| ESO のメトリクスとアラート | ESO、OpenShift のモニタリング | ExternalSecret の同期の状態をメトリクスで出し、失敗が続いたら通知する | △ |

## 3. OCI 側の監視(M1〜M5)

### 3.1 監査ログの項目

監査ログの 1 件には、次の項目がある(OCI Audit のスキーマ)。

| 項目 | 内容 | 監視での使い方 |
|---|---|---|
| `data.identity.principalId` | 呼び出したユーザーの OCID | ESO 専用ユーザーに絞る |
| `data.identity.ipAddress` | 呼び出し元の IP | M1: クラスタのサブネット(検証環境では `10.0.16.0/20`)以外 |
| `data.identity.credentials` | 使われた API キー(フィンガープリントを含む) | どの鍵が使われたか。M3・M5 |
| `data.eventName` | 操作の名前 | M2: 想定の操作以外 |
| `data.response.status` | 結果の HTTP ステータス | M1(404)、M3(401) |

ESO 専用ユーザーの**想定の操作**: `GetSecretBundleByName`(または `GetSecretBundle`)、`GetVault`。△(実際の名前は C1 で確認)

### 3.2 通知のルール

Connector Hub で、ソースを Logging(`_Audit`、テナンシ全体)、ターゲットを Notifications のトピックにし、次の条件で絞る。

| ルール | 条件(Connector Hub のログ・フィルター、案) |
|---|---|
| M1 | `data.identity.principalId = '<ESO 専用ユーザー>'` かつ `data.identity.ipAddress` がクラスタのサブネットにない |
| M2 | `data.identity.principalId = '<ESO 専用ユーザー>'` かつ `data.eventName` が想定の操作でない |
| M3 | `data.identity.principalId = '<ESO 専用ユーザー>'` かつ `data.response.status = '401'` |
| M4 | ESO 専用ユーザー・グループ・ポリシー・ネットワーク・ソースへの変更操作(`data.resourceId` か、ユーザーの OCID が対象のもの) |

- M1 は、IP の範囲を正規表現(例: サブネット `10.0.16.0/20` なら `10.0.(1[6-9]\|2[0-9]\|3[01]).`)で書くか、検索のクエリで書く。△(Connector Hub のフィルターの書き方は C2 で確認)
- M4 の、アイデンティティ・ドメイン内の変更(ユーザーの API キーの追加など)が OCI Audit に出るか、ドメイン側の監査レポートだけかは要確認。？(C3)
- 通知が多すぎると見なくなる。M1・M2・M4 は即時通知、M3 は一定回数以上で通知、を基本にする。

### 3.3 古い鍵の検出(M5)

| 方法 | 内容 |
|---|---|
| Cloud Guard | API キーの古さを検出するルールを使う。△ |
| 定期的な確認 | `oci iam user api-key list --user-id <ESO 専用ユーザー>` の `time-created` が 90 日(D1)を超えていないかを、月 1 回確認する(運用手順) |

## 4. OpenShift 側の監視(M6・M7)

### 4.1 鍵の Secret の取得(M6)

OpenShift の監査ログに、`oci-eso-credentials` の Secret を `get` / `list` / `watch` した利用者が記録される。

| 正常 | 異常 |
|---|---|
| ESO のコントローラーの SA(`system:serviceaccount:external-secrets:external-secrets` など) | それ以外の利用者(クラスタ管理者による手作業も含め、すべて確認対象) |

- 監査ログは各コントロールプレーン・ノードに出る。確認は `oc adm node-logs --role=master --path=kube-apiserver/audit.log` で行える(手作業)。
- 継続的に監視するには、OpenShift Logging(ClusterLogForwarder)で監査ログを SIEM などに転送し、そちらで条件を設定する。お客さまの既存の SIEM に合わせる。△

### 4.2 ESO の同期の停止(M7)

| 方法 | 内容 |
|---|---|
| ESO のメトリクス | ExternalSecret の状態(`externalsecret_status_condition` など)を、OpenShift のユーザー・ワークロードのモニタリングで集め、`Ready=False` が一定時間続いたらアラートを出す。△(Red Hat 版での取得方法は要確認) |
| 定期的な確認 | `oc get externalsecret -A` で `READY=False` のものを探す |

## 5. 通知を受けたときの対応(案)

| ルール | 最初の対応 |
|---|---|
| M1・M6 | **鍵の漏えいとして扱う。** OCI で API キーを削除し、4.3 のローテーションで新しい鍵を入れる。削除の反映には時間差がある可能性があるが、その間は通信元の条件が守りになる([oci-apikey-hardening.md](oci-apikey-hardening.md) 8.4) |
| M2 | 誰が、どの鍵で、何をしたかを監査ログで確認する。正規の作業でなければ M1 と同じ |
| M4 | 変更の申請と照合する。申請がなければ元に戻し、管理者の権限を確認する |
| M3・M5・M7 | 設定の誤りやローテーション漏れとして、手順を確認する |

誰が受けて、何分以内に対応するかは、[oci-apikey-hardening.md](oci-apikey-hardening.md) の D3 で決める。

## 6. 検証項目

| # | 内容 | 方法 | 変更 |
|---|---|---|---|
| C1 | **監査ログに何が記録されているか**(ESO の読み取り、踏み台サーバからの 404、鍵の入れ替え時の 401) | Logging の検索で、ESO 専用ユーザーの 2026-12-17 の記録を見る | なし |
| C2 | Connector Hub + Notifications で、条件に合う記録だけがメールで届くか | トピックとコネクターを作り、ESO に読み直させて通知を確認する | OCI |
| C3 | アイデンティティ・ドメイン内の変更(API キーの追加・削除)が OCI Audit に出るか | C1 と同じ検索で、05:18 UTC の追加と、その後の削除を探す | なし |
| C4 | OpenShift の監査ログに、`oci-eso-credentials` の Secret の取得が出るか | `oc adm node-logs` で、検証中の取得(4.2 の手順、V4 のコピー)を探す | なし |
