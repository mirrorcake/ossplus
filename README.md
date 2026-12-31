# ossutil+

OSS 并行上传、下载、复制，以及 M3U8 和 FFmpeg 分片索引处理。

```text
Usage of ossplus:
  -b string
        temp file for two-phase (media) download, default {output}.temp
  -c string
        AKs config file
  -d int
        sign duration in seconds (default 3600)
  -e string
        OSS endpoint
  -i string
        OSS/STS AK id
  -k string
        OSS/STS AK secret
  -l int
        maximum STS cache age in seconds, -1 disables caching (default 7200)
  -m string
        input mode: json, m3u8, csv, concat, or sts (default "json")
  -n int
        number of segments to sign, -1 for all, default 0 not sign
  -o string
        output filename, required for m3u8, csv, and concat
  -r string
        m3u8 range to download, in the format of startIdx:endIdx, default all
  -role string
        STS role name or full role ARN
  -s string
        STS host
  -t string
        STS security token
  -u string
        STS user ID
  -v    show version
  -w string
        write JSON report to this file, default to stdout
  -x int
        max parallel routines of loading (default 200)
  -z string
        STS token cache file (default ".stscache")
```

- `-m` 支持 `json`（默认）、`m3u8`、`csv`、`concat` 和 `sts` 五种模式。
- 使用 STS 时通过 `-u` 指定用户 ID。使用临时凭证访问 OSS 时还需要配置 OSS endpoint。

### JSON 输入格式

```json
{
  "type": "json",
  "value": {
    "direction": "down",
    "data": [
      {"bucket": "example-bucket", "obj": "docs/a.txt", "local": "/tmp/a.txt"},
      {"bucket": "example-bucket", "obj": "docs/b.txt", "local": "/tmp/b.txt"}
    ]
  }
}
```

- `type` 支持 `json`、`m3u8`、`csv` 和 `concat`。后三种模式也可以通过 `-m` 直接指定，并用 `-o` 设置输出文件。
- `direction`支持`down|up|copy`
    - `copy`是从`src_bucket.local => bucket.obj`，src_bucket缺省时为bucket

### config

```json
{
  "id": "foo",
  "secret": "bar",
  "token": "",
  "endpoint": "https://oss-cn-shanghai.aliyuncs.com",
  "sts": {
    "id": "",
    "secret": "",
    "endpoint": "https://sts.cn-shanghai.aliyuncs.com",
    "user_id": "",
    "role": "ExampleRole"
  }
}
```

*注：inner在此endpoint指定*

### cli用例

`ossplus -c ak.json payload.json` or `ossplus -c ak.json '{json-content-here}'` for json mode.

#### 下载 M3U8

```sh
playlist=oss://example-bucket/video/playlist.m3u8
ossplus -c ak.json -m m3u8 -o /tmp/local.m3u8 "$playlist"
ffprobe /tmp/local.m3u8

# 只下载第 0 到第 3 个分片（包含两端）
ossplus -c ak.json -m m3u8 -r 0:3 -o /tmp/preview.m3u8 "$playlist"
```

输出的播放列表指向本地分片，原始播放列表默认保存为 `{output}.temp`。
支持 CMAF 和多个分片共用同一对象的 Byte Range 播放列表。

#### 下载 FFmpeg 分片（CSV 和 concat）

两种模式都从 OSS 读取 FFmpeg 生成的三列 CSV，下载其中列出的分片。CSV 不带表头，每行依次为文件名、开始时间和结束时间，时间单位为秒。

```csv
part-00.mp4,0.000000,6.000000
part-01.mp4,6.000000,12.000000
```

文件名按 CSV 所在的 OSS 目录解析。例如，`video/segments.csv` 中的 `part-00.mp4` 对应 `video/part-00.mp4`。如果第一列已含 `/`，则按同一 Bucket 内的完整对象名处理。

```sh
index=oss://example-bucket/video/segments.csv

# csv 保留起止时间，将第一列改为分片的本地绝对路径
ossplus -c ak.json -m csv -o /tmp/local.csv "$index"

# concat 按 CSV 顺序生成本地拼接列表
ossplus -c ak.json -m concat -o /tmp/local.ffconcat "$index"
ffprobe -f concat -safe 0 -i /tmp/local.ffconcat
ffmpeg -f concat -safe 0 -i /tmp/local.ffconcat -c copy /tmp/merged.mp4
```

原始 CSV 默认保存为 `{output}.temp`，可用 `-b` 指定其他路径。分片下载到原始 CSV 的本地目录。要合并成一个媒体文件，请执行上面的 FFmpeg 命令。

也可以通过 JSON 提交一个索引对象。将 `type` 改为 `csv` 并调整 `local` 即可输出本地 CSV。

```json
{
  "type": "concat",
  "value": {
    "direction": "down",
    "data": [
      {"bucket": "example-bucket", "obj": "video/segments.csv", "local": "/tmp/local.ffconcat"}
    ]
  }
}
```

#### 使用STS

```sh
# ak.sts.json 包含 sts.id、sts.secret、sts.endpoint、sts.role
ossplus -c ak.sts.json -u ${user_id} -m sts

# 使用sts下载上面同样的m3u8
ossplus -c ak.sts.json -u ${user_id} -m m3u8 -o /tmp/local.m3u8 oss://example-bucket/video/playlist.m3u8
```

#### 直接参数输入json

```sh
ossplus -c ak.sts.json -u ${user_id} '{"type":"json","value":{"direction":"down","data":[{"bucket":"example-bucket","obj":"docs/test.json","local":"/tmp/test.json"}]}}'
```

#### 从stdin输入json

用`-`代指stdin，适用于json较大时

```sh
echo '{"type":"json","value":{"direction":"down","data":[{"bucket":"example-bucket","obj":"docs/test.json","local":"/tmp/test.json"}]}}' | ossplus -c ak.sts.json -u ${user_id} -
# or
# cat direct-input.json | ossplus -c ak.json -
```

#### Sign URL for Playing

```sh
ossplus -c ak.json -m m3u8 -n 2 -d 36000 -o /tmp/sign.m3u8 oss://example-bucket/video/playlist.m3u8
```

- `-n`控制sign行为（默认0关闭），目前仅支持m3u8 mode
- `--demuxer-lavf-o="protocol_whitelist=[file,http,tls,tcp,udp,crypto]"` for mpv (https://mpv.io/)
- `-protocol_whitelist 'file,crypto,data,http,tcp'` for ffmpeg/ffplay

### package引入

```go
import "github.com/mirrorcake/ossplus"
```

详见[cmd/main.go](cmd/main.go)

### 后续计划

- [x] m3u8/cmaf（byte-range）完整下载
- [x] 下载 FFmpeg CSV 中的分片，输出本地 CSV 或 ffconcat 列表
- [x] 支持STS
- [x] 支持直接输入JSON payload（或从stdin）
- [x] 支持oss copy https://help.aliyun.com/document_detail/31979.html
- [x] 支持sign m3u8/cmaf（可指定head -n片）
- [x] 支持m3u8只下载指定序号范围分片
- [ ] 单文件fallback ossutil
- [ ] 其他

### 构建和测试

需要 Go 1.24 或更新版本。模块路径为 github.com/mirrorcake/ossplus。

~~~sh
go test -race ./...
go vet ./...
make build
make build GOOS=linux GOARCH=arm64
make build GOOS=windows GOARCH=amd64
~~~

默认二进制保存到 build/ossplus-{GOOS}-{GOARCH}，Windows 带 .exe 后缀。
GitHub Actions 会在 Linux、macOS 和 Windows 执行测试及编译。

### STS 与缓存

STS 使用标准 AssumeRole。通过配置中的 sts.role 或 -role 明确指定角色名或完整 ARN。
需要用 -u 指定账号 ID，并确保 AK 对该角色具有 AssumeRole 权限。旧内部接口已移除。

没有协议的 OSS endpoint 默认补充 https://。STS endpoint 必须使用 HTTPS。
-m sts 会按命令用途将凭证输出到 JSON 结果，普通传输不会把凭证打印到日志。

-l 是缓存允许的最大年龄，默认 7200 秒。凭证到期前 30 秒会提前刷新。
-l -1 或 -z "" 可关闭缓存。相对缓存路径放在系统用户缓存目录的 ossplus 子目录中，
绝对路径按指定位置保存。缓存权限为 0600，按账号、角色、STS endpoint 和 AK ID 隔离。
旧缓存因缺少新元数据会失效，并在下次成功请求后更新。

### 媒体路径与失败处理

-r 使用从零开始的分片下标，包含起止两端。空值表示全部，负结束下标从末尾计算，
例如 0:-1 表示全部。格式错误和越界范围会返回错误，输出的媒体序号保留原始偏移。

支持以 oss://、HTTP 或 HTTPS 表示的 OSS 对象地址。绝对分片地址按其 Bucket 和对象名处理，
使用配置的 OSS endpoint 和凭证访问，不作为任意 HTTP 下载器。

媒体分片存放在索引临时文件的本地目录。无法区分的本地文件名、分片与索引输出的路径冲突会报错。
分片下载全部成功后才原子替换最终索引。失败时保留原输出，已下载的分片可能保留以供排查。
SDK 的 Context 可取消正在进行的内置传输及重试等待。
