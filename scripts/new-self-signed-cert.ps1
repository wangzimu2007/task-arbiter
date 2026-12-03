<#
  new-self-signed-cert.ps1 —— 为「局域网 HTTPS」生成自签证书（PEM），落在数据目录并收紧 ACL

  用途：
    T52 的可选 LAN TLS（arbiter serve/service 的 -tls-cert / -tls-key）需要一对 PEM
    证书/私钥。本脚本用 Windows 自带的 .NET Framework 生成（**不需要 openssl**），
    生成后立即收紧 ACL：目录 SYSTEM/Administrators 完全控制 + 当前用户可进入，
    私钥文件 SYSTEM/Administrators 完全控制 + 当前用户只读（跟 lan-token.txt 同一口径）。
    私钥永远不会写进仓库：默认输出到 <仓库>/data/tls（data/ 已在 .gitignore）。

  谁调用：
    - 用户手工：powershell -NoProfile -ExecutionPolicy Bypass -File scripts\new-self-signed-cert.ps1
    - scripts\deploy*.ps1 / 运维文档（docs\LAN-ACCESS.md）引用

  参数：
    -OutDir      输出目录；默认 <仓库根>\data\tls。目录不存在会创建。
    -CommonName  证书 CN；默认 "task-arbiter LAN"
    -DnsName     SAN 里的 DNS 名；默认 localhost
    -IpAddress   SAN 里的 IP；默认自动取本机私网 IPv4（可能多个）+ 127.0.0.1
    -Days        有效期天数；默认 825（浏览器/安卓对自签证书的常见上限）
    -Force       已存在同名文件时覆盖（默认拒绝，避免误覆盖正在用的证书）

  输出：
    <OutDir>\lan-cert.pem   证书（PEM，含完整证书）
    <OutDir>\lan-key.pem    私钥（PEM，PKCS#8）
    控制台打印 SHA-256 指纹（与 /api/lan-info 的 tls.fingerprintSha256 同口径）、SAN、
    有效期，以及可以直接粘给 arbiter 的 -tls-cert/-tls-key 参数。
    指纹值得抄给用户/客户端做首次信任核对（手机上看「证书 SHA-256 指纹」应一致）。

  依赖：Windows PowerShell 5.1（.NET Framework 4.7.2+，Win10/11 自带）；icacls.exe。
  退出码：0 成功；1 失败（参数错误/文件已存在/生成或 ACL 失败）。

  已知坑：
    - PS5.1/.NET Framework 的 CertificateRequest.CreateSelfSigned 返回的证书**不带私钥**，
      必须 CopyWithPrivateKey 补上（.NET Core 才有自动关联，别把 PS7 的行为套过来）。
    - .NET Framework 没有 ExportPkcs8PrivateKey/ExportRSAPrivateKey，这里从
      RSACryptoServiceProvider.ExportCspBlob(true) 手工编码 PKCS#1 → PKCS#8 DER。
    - 本脚本必须在 Windows PowerShell 5.1 下保持 UTF-8 BOM（check-bom.ps1 会查）。
#>
[CmdletBinding()]
param(
    [string]$OutDir = '',
    [string]$CommonName = 'task-arbiter LAN',
    [string[]]$DnsName = @('localhost'),
    [string[]]$IpAddress = @(),
    [int]$Days = 825,
    [switch]$Force
)

$ErrorActionPreference = 'Stop'
$currentUserSid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value

# ---------- 路径：全部从 $PSScriptRoot 推导，不写死任何本机绝对路径 ----------
$repoRoot = Split-Path -Parent $PSScriptRoot
if (-not $OutDir) {
    $OutDir = Join-Path (Join-Path $repoRoot 'data') 'tls'
}
$OutDir = [IO.Path]::GetFullPath($OutDir)
$certPath = Join-Path $OutDir 'lan-cert.pem'
$keyPath = Join-Path $OutDir 'lan-key.pem'

if ($Days -lt 1 -or $Days -gt 3650) {
    throw "-Days 必须在 1..3650（收到 $Days）"
}
if (-not $Force) {
    foreach ($p in @($certPath, $keyPath)) {
        if (Test-Path -LiteralPath $p) {
            throw "目标文件已存在：$p（确认要覆盖请加 -Force；正在用的证书被覆盖会导致手机/PWA 连不上）"
        }
    }
}
# -Force 覆盖前先给当前用户临时 F：证书/私钥文件按秘密文件收紧成「当前用户 R」，
# 只读权限下 WriteAllText 会 Access denied；写完会立刻按原基线重新收紧。
if ($Force) {
    foreach ($p in @($certPath, $keyPath)) {
        if (Test-Path -LiteralPath $p) {
            $null = & icacls.exe $p /grant ("*${currentUserSid}:(F)") 2>&1
        }
    }
}

# ---------- SAN 里的 IP：默认取本机私网 IPv4 + 127.0.0.1 ----------
function Get-DefaultPrivateIPv4 {
    $out = New-Object System.Collections.Generic.List[string]
    try {
        foreach ($iface in [System.Net.NetworkInformation.NetworkInterface]::GetAllNetworkInterfaces()) {
            if ($iface.OperationalStatus -ne [System.Net.NetworkInformation.OperationalStatus]::Up) { continue }
            if ($iface.NetworkInterfaceType -eq [System.Net.NetworkInformation.NetworkInterfaceType]::Loopback) { continue }
            foreach ($u in $iface.GetIPProperties().UnicastAddresses) {
                $ip = $u.Address
                if ($ip.AddressFamily -ne [System.Net.Sockets.AddressFamily]::InterNetwork) { continue }
                $bytes = $ip.GetAddressBytes()
                $isPrivate = ($bytes[0] -eq 10) -or
                    ($bytes[0] -eq 172 -and $bytes[1] -ge 16 -and $bytes[1] -le 31) -or
                    ($bytes[0] -eq 192 -and $bytes[1] -eq 168)
                if ($isPrivate -and -not $out.Contains($ip.ToString())) { $out.Add($ip.ToString()) }
            }
        }
    } catch {
        Write-Warning ("枚举本机私网地址失败（SAN 只含 127.0.0.1）：" + $_.Exception.Message)
    }
    return @($out)
}
if ($IpAddress.Count -eq 0) {
    $local = @(Get-DefaultPrivateIPv4)
    $IpAddress = @(@('127.0.0.1') + $local)
} elseif (-not ($IpAddress -contains '127.0.0.1')) {
    $IpAddress = @(@('127.0.0.1') + $IpAddress)
}
$IpAddress = @($IpAddress | Select-Object -Unique)

# ---------- DER 编码小工具（PKCS#1/PKCS#8 手工编码用） ----------
function Get-DerLength([int]$n) {
    if ($n -lt 0x80) { return [byte[]]@([byte]$n) }
    $parts = @()
    $v = $n
    while ($v -gt 0) {
        $parts = @([byte]($v -band 0xFF)) + $parts
        $v = $v -shr 8
    }
    return [byte[]](@([byte](0x80 -bor $parts.Count)) + $parts)
}

function New-DerElement([byte]$tag, [byte[]]$content) {
    if ($null -eq $content) { $content = [byte[]]@() }
    $len = Get-DerLength $content.Length
    $out = New-Object byte[] (1 + $len.Length + $content.Length)
    $out[0] = $tag
    [Array]::Copy($len, 0, $out, 1, $len.Length)
    if ($content.Length -gt 0) {
        [Array]::Copy($content, 0, $out, 1 + $len.Length, $content.Length)
    }
    return $out
}

function New-DerInteger([byte[]]$unsignedBigEndian) {
    if ($null -eq $unsignedBigEndian -or $unsignedBigEndian.Length -eq 0) {
        return New-DerElement 0x02 ([byte[]]@(0))
    }
    # 去前导 0；DER 正整数最简编码
    $start = 0
    while ($start -lt ($unsignedBigEndian.Length - 1) -and $unsignedBigEndian[$start] -eq 0) { $start++ }
    $trim = New-Object byte[] ($unsignedBigEndian.Length - $start)
    [Array]::Copy($unsignedBigEndian, $start, $trim, 0, $trim.Length)
    # 最高位为 1 时补 0x00，避免被当成负数
    if (($trim[0] -band 0x80) -ne 0) {
        $padded = New-Object byte[] ($trim.Length + 1)
        [Array]::Copy($trim, 0, $padded, 1, $trim.Length)
        $trim = $padded
    }
    return New-DerElement 0x02 $trim
}

function New-DerSequence([object[]]$elements) {
    $ms = New-Object System.IO.MemoryStream
    foreach ($e in $elements) {
        if ($null -eq $e) { continue }
        $bytes = [byte[]]$e
        $ms.Write($bytes, 0, $bytes.Length)
    }
    return New-DerElement 0x30 $ms.ToArray()
}

function New-DerOctetString([byte[]]$content) {
    return New-DerElement 0x04 $content
}

# ConvertTo-BigEndian：CAPI blob 里的整数是 little-endian，转成大端并去前导 0。
function ConvertTo-BigEndian([byte[]]$le) {
    $be = New-Object byte[] $le.Length
    for ($i = 0; $i -lt $le.Length; $i++) { $be[$i] = $le[$le.Length - 1 - $i] }
    return $be
}

# ConvertTo-Pem：DER → PEM（64 字符一行，CRLF）。
function ConvertTo-Pem([string]$type, [byte[]]$der) {
    $b64 = [Convert]::ToBase64String($der, [Base64FormattingOptions]::None)
    $sb = New-Object System.Text.StringBuilder
    [void]$sb.Append("-----BEGIN $type-----$([Environment]::NewLine)")
    for ($i = 0; $i -lt $b64.Length; $i += 64) {
        $n = [Math]::Min(64, $b64.Length - $i)
        [void]$sb.Append($b64.Substring($i, $n))
        [void]$sb.Append([Environment]::NewLine)
    }
    [void]$sb.Append("-----END $type-----$([Environment]::NewLine)")
    return $sb.ToString()
}

# Get-BlobSlice：取 CAPI blob 的一段（PKCS#1 各字段按固定偏移切）。
function Get-BlobSlice([byte[]]$Blob, [int]$Offset, [int]$Count) {
    if ($Offset -lt 0 -or $Count -lt 0 -or ($Offset + $Count) -gt $Blob.Length) {
        throw "CAPI PRIVATEKEYBLOB 越界：offset=$Offset count=$Count len=$($Blob.Length)"
    }
    $out = New-Object byte[] $Count
    [Array]::Copy($Blob, $Offset, $out, 0, $Count)
    return $out
}

# Export-RsaPrivateKeyPkcs8 —— 从 RSACryptoServiceProvider 导出 PKCS#8 PEM。
#
# 为什么手工编码：Windows PowerShell 5.1 的 .NET Framework 没有
# ExportPkcs8PrivateKey/ExportRSAPrivateKey（那是 .NET Core 才有的 API），
# 只能拿 CAPI PRIVATEKEYBLOB 自己拼 PKCS#1 → 包一层 PKCS#8。
function Export-RsaPrivateKeyPkcs8([System.Security.Cryptography.RSACryptoServiceProvider]$Rsa) {
    $blob = $Rsa.ExportCspBlob($true)   # PRIVATEKEYBLOB
    if ($blob.Length -lt 20) { throw 'CAPI PRIVATEKEYBLOB 太短' }
    $bitLen = [BitConverter]::ToInt32($blob, 12)
    if ($bitLen -le 0 -or ($bitLen % 16) -ne 0) { throw "PRIVATEKEYBLOB 位长异常：$bitLen" }
    $byteLen = [int]($bitLen / 8)
    $halfLen = [int]($bitLen / 16)

    # 布局（MS-CAPI）：header 8B + RSAPUBKEY 12B，其后依次是
    # modulus(byteLen) p halfLen q halfLen dP halfLen dQ halfLen qInv halfLen d byteLen
    $offset = 20
    $modulus = Get-BlobSlice $blob $offset $byteLen
    $offset += $byteLen
    $p = Get-BlobSlice $blob $offset $halfLen
    $offset += $halfLen
    $q = Get-BlobSlice $blob $offset $halfLen
    $offset += $halfLen
    $dp = Get-BlobSlice $blob $offset $halfLen
    $offset += $halfLen
    $dq = Get-BlobSlice $blob $offset $halfLen
    $offset += $halfLen
    $qinv = Get-BlobSlice $blob $offset $halfLen
    $offset += $halfLen
    $d = Get-BlobSlice $blob $offset $byteLen
    $pubExpLe = Get-BlobSlice $blob 16 4

    # RSAPrivateKey ::= SEQUENCE { version, n, e, d, p, q, dP, dQ, qInv }
    $pkcs1 = New-DerSequence @(
        (New-DerInteger ([byte[]]@(0))),
        (New-DerInteger (ConvertTo-BigEndian $modulus)),
        (New-DerInteger (ConvertTo-BigEndian $pubExpLe)),
        (New-DerInteger (ConvertTo-BigEndian $d)),
        (New-DerInteger (ConvertTo-BigEndian $p)),
        (New-DerInteger (ConvertTo-BigEndian $q)),
        (New-DerInteger (ConvertTo-BigEndian $dp)),
        (New-DerInteger (ConvertTo-BigEndian $dq)),
        (New-DerInteger (ConvertTo-BigEndian $qinv))
    )
    # rsaEncryption OID 1.2.840.113549.1.1.1（DER 内容 9 字节）+ NULL 参数
    $rsaOid = [byte[]]@(0x2A, 0x86, 0x48, 0x86, 0xF7, 0x0D, 0x01, 0x01, 0x01)
    $algId = New-DerSequence @(
        (New-DerElement 0x06 $rsaOid),
        (New-DerElement 0x05 ([byte[]]@()))
    )
    # PrivateKeyInfo ::= SEQUENCE { version, AlgorithmIdentifier, OCTET STRING(pkcs1) }
    $pkcs8 = New-DerSequence @(
        (New-DerInteger ([byte[]]@(0))),
        $algId,
        (New-DerOctetString $pkcs1)
    )
    return ConvertTo-Pem 'PRIVATE KEY' $pkcs8
}

# ---------- ACL：SYSTEM/Administrators 完全控制 + 当前用户只读（文件）/完全控制（目录） ----------
function Set-HardenedAcl([string]$Path, [bool]$IsDirectory) {
    $systemSid = 'S-1-5-18'
    $adminsSid = 'S-1-5-32-544'
    $userSid = $currentUserSid
    $userMask = ':(R)'
    if ($IsDirectory) { $userMask = ':(F)' }
    $icaclsArgs = @(
        ('"' + $Path + '"'),
        '/inheritance:r',
        '/grant:r', "*${systemSid}:(F)",
        '/grant:r', "*${adminsSid}:(F)",
        '/grant:r', ("*$userSid$userMask")
    )
    $output = & icacls.exe @icaclsArgs 2>&1
    if ($LASTEXITCODE -ne 0) {
        throw "icacls 收紧 ACL 失败（$Path）：$output"
    }
    # 回读校验：不再继承 + 当前用户仍能读
    $acl = Get-Acl -LiteralPath $Path
    if (-not $acl.AreAccessRulesProtected) {
        throw "ACL 校验失败：$Path 仍允许继承"
    }
}

# ---------- 生成 ----------
Write-Host "生成自签证书：$OutDir"
Write-Host ("  CN={0}  SAN DNS={1}  SAN IP={2}  有效期 {3} 天" -f $CommonName, ($DnsName -join ','), ($IpAddress -join ','), $Days)

if (-not (Test-Path -LiteralPath $OutDir)) {
    New-Item -ItemType Directory -Path $OutDir -Force | Out-Null
}

$rsa = New-Object System.Security.Cryptography.RSACryptoServiceProvider 2048
try {
    $distinguishedName = New-Object System.Security.Cryptography.X509Certificates.X500DistinguishedName ("CN=$CommonName")
    $req = New-Object System.Security.Cryptography.X509Certificates.CertificateRequest(
        $distinguishedName,
        $rsa,
        [System.Security.Cryptography.HashAlgorithmName]::SHA256,
        [System.Security.Cryptography.RSASignaturePadding]::Pkcs1)

    # SAN：DNS + IP（手机/PWA 按 IP 访问，SAN 里必须有该 IP，否则浏览器仍报证书错误）
    $sanBuilder = New-Object System.Security.Cryptography.X509Certificates.SubjectAlternativeNameBuilder
    foreach ($d in $DnsName) { $sanBuilder.AddDnsName([string]$d) }
    foreach ($ipText in $IpAddress) {
        $sanBuilder.AddIpAddress([System.Net.IPAddress]::Parse([string]$ipText))
    }
    $req.CertificateExtensions.Add($sanBuilder.Build($false))

    # KeyUsage：数字签名 + 密钥加密（TLS 服务端证书标准组合）
    $keyUsage = New-Object System.Security.Cryptography.X509Certificates.X509KeyUsageExtension(
        ([System.Security.Cryptography.X509Certificates.X509KeyUsageFlags]::DigitalSignature -bor
         [System.Security.Cryptography.X509Certificates.X509KeyUsageFlags]::KeyEncipherment), $false)
    $req.CertificateExtensions.Add($keyUsage)

    # EKU：serverAuth（1.3.6.1.5.5.7.3.1），否则部分客户端会当「用途不明」拒绝
    $ekuOids = New-Object System.Security.Cryptography.OidCollection
    [void]$ekuOids.Add((New-Object System.Security.Cryptography.Oid '1.3.6.1.5.5.7.3.1'))
    $eku = New-Object System.Security.Cryptography.X509Certificates.X509EnhancedKeyUsageExtension($ekuOids, $false)
    $req.CertificateExtensions.Add($eku)

    # BasicConstraints：CA=false（这是服务端叶子证书，不是 CA）
    $basicConstraints = New-Object System.Security.Cryptography.X509Certificates.X509BasicConstraintsExtension($false, $false, 0, $true)
    $req.CertificateExtensions.Add($basicConstraints)

    $notBefore = [DateTimeOffset]::Now.AddHours(-1)   # 容忍本机时钟略慢
    $notAfter = [DateTimeOffset]::Now.AddDays($Days)
    $cert = $req.CreateSelfSigned($notBefore, $notAfter)
    if (-not $cert.HasPrivateKey) {
        # PS5.1/.NET Framework 的已知行为：CreateSelfSigned 不带私钥，必须补
        $cert = $cert.CopyWithPrivateKey($rsa)
    }

    $certPem = ConvertTo-Pem 'CERTIFICATE' $cert.RawData
    $keyPem = Export-RsaPrivateKeyPkcs8 $rsa
} finally {
    $rsa.Dispose()
}

# 先写文件、最后收紧 ACL（目录先收紧成只读会让非管理员写不进去，与 Go 端顺序一致）
[IO.File]::WriteAllText($certPath, $certPem, (New-Object System.Text.UTF8Encoding($false)))
[IO.File]::WriteAllText($keyPath, $keyPem, (New-Object System.Text.UTF8Encoding($false)))
Set-HardenedAcl -Path $OutDir -IsDirectory $true
Set-HardenedAcl -Path $certPath -IsDirectory $false
Set-HardenedAcl -Path $keyPath -IsDirectory $false

# ---------- 指纹与摘要 ----------
$sha256 = [System.Security.Cryptography.SHA256]::Create()
try {
    $hash = $sha256.ComputeHash($cert.RawData)
} finally {
    $sha256.Dispose()
}
$fingerprint = ([BitConverter]::ToString($hash) -replace '-', '').ToLowerInvariant()
$notAfterText = $cert.NotAfter.ToString('yyyy-MM-dd HH:mm:ss')

Write-Host ''
Write-Host '证书已生成（私钥不进仓库，ACL 已收紧到 SYSTEM/Administrators）：' -ForegroundColor Green
Write-Host ("  证书： {0}" -f $certPath)
Write-Host ("  私钥： {0}" -f $keyPath)
Write-Host ("  有效期至：{0}" -f $notAfterText)
Write-Host ("  SAN IP：{0}" -f ($IpAddress -join ', '))
Write-Host ("  叶证书 SHA-256 指纹：{0}" -f $fingerprint) -ForegroundColor Cyan
Write-Host ''
Write-Host '启用方式（arbiter serve / service install 加这两个参数；默认不开）：'
Write-Host ("  -tls-cert `"{0}`" -tls-key `"{1}`"" -f $certPath, $keyPath)
Write-Host ''
Write-Host '首次信任：手机/PWA 打开 https://<本机私网IP>:<端口> 时若提示证书不受信任，'
Write-Host '先在桌面端 /api/lan-info（设置抽屉）核对 tls.fingerprintSha256，'
Write-Host '再在手机「查看证书详情」里比对 SHA-256 指纹；一致即可继续。'
Write-Host '更完整的方案对比与操作步骤见 docs\LAN-ACCESS.md。'
exit 0
