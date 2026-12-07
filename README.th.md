# FileBridge

ตัวจัดการไฟล์สองแผงที่เร็ว สำหรับเครื่องของคุณและเซิร์ฟเวอร์ของคุณ
คัดลอกและย้ายไฟล์ระหว่างเครื่องนี้กับเซิร์ฟเวอร์ **SFTP**, **FTP** และ **FTPS**
กี่เครื่องก็ได้ หรือจากเซิร์ฟเวอร์หนึ่งไปอีกเซิร์ฟเวอร์ตรง ๆ ในหน้าต่างเดียว

[English](README.md) · [เว็บไซต์](https://goragodwiriya.github.io/filebridge/) · [ดาวน์โหลด](https://github.com/goragodwiriya/filebridge/releases/latest)

![FileBridge ภาษาไทย: เครื่องนี้อยู่แผงซ้าย เซิร์ฟเวอร์ SFTP อยู่แผงขวา](docs/images/main-th.png)

## ทำไมถึงเร็ว

| | แบบเดิม (ทีละไฟล์) | FileBridge | |
|---|---:|---:|---:|
| อัปโหลดไฟล์เล็ก 2,000 ไฟล์ | 47.4 วินาที | **1.6 วินาที** | 30 เท่า |
| ดาวน์โหลดไฟล์เล็ก 2,000 ไฟล์ | 48.7 วินาที | **1.4 วินาที** | 35 เท่า |
| ดาวน์โหลดไฟล์ 256 MB หนึ่งไฟล์ | 8.9 วินาที | **3.0 วินาที** | 3 เท่า |
| อัปโหลดไฟล์ 256 MB หนึ่งไฟล์ | 8.7 วินาที | **3.0 วินาที** | 3 เท่า |

*วัดกับเซิร์ฟเวอร์ SSH ของชุดทดสอบ ผ่านเครือข่ายจำลองที่หน่วง 30 ms ถ่ายโอนพร้อมกัน 4 ไฟล์
(`FB_BENCH=1 go test ./internal/transfer -run SpeedComparison -v`)*

- **ไฟล์เล็กถูกส่งรวมเป็น tar stream** ปกติไฟล์หนึ่งไฟล์บน SSH ต้องเปิด เขียน และปิด
  รวมสามรอบไป–กลับ ถ้าเซิร์ฟเวอร์มี shell และ GNU tar หรือ bsdtar FileBridge จะรวมไฟล์เล็ก
  หลายร้อยไฟล์เป็นสตรีมเดียว เปลี่ยนชื่อระหว่างทางเพื่อให้กติกาไฟล์ซ้ำยังทำงานเหมือนเดิม
  แล้วแตกออกที่ปลายทาง เซิร์ฟเวอร์ที่ไม่มี shell จะใช้วิธีปกติโดยอัตโนมัติ
- **ไฟล์ใหญ่ถูกแบ่งส่งหลายช่วงพร้อมกัน** ช่อง SSH หนึ่งช่องส่งข้อมูลได้ไม่เกินหนึ่ง window
  ต่อหนึ่งรอบไป–กลับ ไฟล์ใหญ่จึงถูกแบ่งเป็นช่วงละ 32 MB แล้วส่งผ่านหลายช่องพร้อมกัน
- **การเชื่อมต่อเปิดค้างไว้** การเชื่อมต่อ SSH เดียวต่อเซิร์ฟเวอร์ใช้ร่วมกันทุกแผง ทุกการไล่รายการ
  และทุกงานถ่ายโอน เปิดโฟลเดอร์ถัดไปใช้แค่หนึ่งรอบไป–กลับ ไม่ต้อง handshake ใหม่
- **ไล่รายการไปพร้อมกับคัดลอก** ไฟล์แรกเริ่มส่งตั้งแต่ส่วนที่เหลือของโฟลเดอร์ยังไล่ไม่เสร็จ
  โดยไล่ทีละ 8 โฟลเดอร์พร้อมกัน
- **เซิร์ฟเวอร์เดียวกันไม่ต้องอ้อม** คัดลอกหรือย้ายภายในเซิร์ฟเวอร์ SSH เดียวกันจะสั่ง
  `cp -a` / `mv` บนเครื่องนั้นเลย

## ความสามารถ

- สองแผงอิสระ แต่ละแผงต่อคนละที่ได้: เครื่องนี้ (ทั้งเครื่อง บน Windows เห็นทุกไดรฟ์),
  SFTP, FTP หรือ FTPS
- คัดลอกหรือย้ายด้วยปุ่มลูกศร ลากวาง หรือ <kbd>F5</kbd> / <kbd>F6</kbd>
  ลากไฟล์จากโปรแกรมจัดการไฟล์ของระบบมาวางบนแผงเพื่ออัปโหลด
- ใน Nemo คลิกขวาที่โฟลเดอร์แล้วเลือก **เปิดใน FileBridge** หรือคลิกขวาที่พื้นที่ว่างในโฟลเดอร์แล้วเลือก
  **เปิดโฟลเดอร์นี้ใน FileBridge** เพื่อเปิดโฟลเดอร์นั้นในแผงซ้าย พร้อมอัปโหลดได้ทันที
  ถ้ายังไม่ได้เปิดโปรแกรม FileBridge จะเปิดขึ้นมาให้ ถ้าเปิดอยู่แล้วหน้าต่างเดิมจะเปลี่ยนไปที่โฟลเดอร์นั้น
  แพ็กเกจ `.deb` ติดตั้งทั้งสองเมนูให้โดยอัตโนมัติ ส่วน `make install-user` ติดตั้งลง `~/.local`
  ถ้าใช้ไฟล์ tar.gz ให้วาง `filebridge` ไว้ใน PATH แล้วคัดลอก `filebridge.nemo_action` และ
  `filebridge-here.nemo_action` ไปที่ `~/.local/share/nemo/actions/`
- คิวถ่ายโอนเบื้องหลัง บอกความคืบหน้า ความเร็ว เวลาที่เหลือ ยกเลิกหรือสั่งใหม่ได้
- เลือกวิธีจัดการไฟล์ซ้ำได้ทุกงาน: เขียนทับ / เฉพาะที่ใหม่กว่า / เก็บทั้งสองไฟล์ / ข้าม
- สร้างโฟลเดอร์ เปลี่ยนชื่อ ลบ แก้สิทธิ์ (chmod) แก้ไฟล์ข้อความในตัว ดูรูปพร้อมซูม
  และกด ← / → ไล่ดูรูปในโฟลเดอร์
- SFTP ด้วยรหัสผ่าน กุญแจส่วนตัว (มี passphrase ได้) หรือ ssh-agent จำ host key
  ตั้งแต่ครั้งแรกที่เชื่อมต่อ · FTP แบบ passive และ active · FTPS แบบ explicit TLS
- กำหนดจำนวนไฟล์ที่ถ่ายโอนพร้อมกันได้รายเซิร์ฟเวอร์ ระบบยึดค่าที่น้อยกว่าของสองฝั่ง
- ใช้คีย์บอร์ดได้ทั้งหมด ธีมมืด/สว่าง ภาษาไทยและอังกฤษ

## ติดตั้ง

ดาวน์โหลดไฟล์ของระบบที่ใช้จาก [รุ่นล่าสุด](https://github.com/goragodwiriya/filebridge/releases/latest)

| ระบบ | ไฟล์ | |
|---|---|---|
| Debian 12, Ubuntu 22.04+, Mint 21+ | `filebridge_<version>_amd64.deb` / `_arm64.deb` | `sudo apt install ./filebridge_*.deb` |
| Linux อื่น ๆ | `filebridge_<version>_linux_<arch>.tar.gz` | ต้องมี GTK 3 และ WebKitGTK 4.1 |
| Windows 10 / 11 | `filebridge_<version>_windows_amd64.zip` | ใช้ WebView2 runtime ที่มากับ Windows |
| macOS 10.15+ | `FileBridge_<version>_macos_universal.zip` | ทั้ง Apple silicon และ Intel |

ไฟล์สำหรับ Windows และ macOS ไม่ได้เซ็นด้วยใบรับรองแบบเสียเงิน บน macOS ให้คลิกขวาที่
FileBridge.app แล้วเลือก **Open** ในครั้งแรก บน Windows ถ้า SmartScreen ถาม ให้เลือก
**More info → Run anyway**

## คีย์ลัด

| ปุ่ม | การทำงาน | ปุ่ม | การทำงาน |
|---|---|---|---|
| <kbd>Tab</kbd> | สลับแผง | <kbd>F5</kbd> | คัดลอกไปอีกแผง |
| <kbd>Enter</kbd> | เปิดโฟลเดอร์ / ไฟล์ | <kbd>F6</kbd> | ย้ายไปอีกแผง |
| <kbd>Backspace</kbd> | ขึ้นหนึ่งระดับ | <kbd>F7</kbd> | สร้างโฟลเดอร์ |
| <kbd>Space</kbd> | เลือกแถวที่เคอร์เซอร์อยู่ | <kbd>F8</kbd> / <kbd>Delete</kbd> | ลบ |
| <kbd>↑</kbd> <kbd>↓</kbd> | เลื่อนเคอร์เซอร์ | <kbd>F2</kbd> | เปลี่ยนชื่อ |
| <kbd>F3</kbd> | เปิดดู | <kbd>F4</kbd> | แก้ไขเป็นข้อความ |
| <kbd>Ctrl</kbd>+<kbd>A</kbd> | เลือกทั้งหมด | <kbd>Ctrl</kbd>+<kbd>R</kbd> | โหลดใหม่ |
| <kbd>Ctrl</kbd>+<kbd>F</kbd> | ไปที่ช่องกรอง | <kbd>Ctrl</kbd>+<kbd>D</kbd> | ดาวน์โหลดลงโฟลเดอร์ |
| <kbd>Ctrl</kbd>+<kbd>H</kbd> | แสดงไฟล์ซ่อน | <kbd>?</kbd> | ดูคีย์ลัดทั้งหมด |

## การตั้งค่าและข้อมูล

ทุกอย่างอยู่ในโฟลเดอร์เดียว เปิดได้จากเมนูผู้ใช้ → **โฟลเดอร์การตั้งค่า**

| ระบบ | โฟลเดอร์ |
|---|---|
| Linux | `~/.config/filebridge/` |
| macOS | `~/Library/Application Support/filebridge/` |
| Windows | `%AppData%\filebridge\` |

| ไฟล์ | เก็บอะไร |
|---|---|
| `settings.json` | จำนวนไฟล์ที่ถ่ายโอนพร้อมกัน (`transferWorkers` ค่าเริ่มต้น 4), timeout, SSH keepalive, ขนาดไฟล์ที่ตัวแก้ไขเปิดได้, ภาษา, ธีม |
| `sites.json` | การเชื่อมต่อที่บันทึกไว้ รหัสผ่าน กุญแจ และ passphrase ถูกเข้ารหัส (XSalsa20-Poly1305) |
| `secret.key` | คีย์ที่ใช้เข้ารหัส — ห้ามแชร์ และสำรองคู่กับ `sites.json` |
| `known_hosts.json` | host key ของ SSH ที่จำไว้ |
| `jobs.json` | ประวัติงานถ่ายโอน |

ใช้โฟลเดอร์อื่นได้ด้วย `filebridge -config <โฟลเดอร์>` และดูเวอร์ชันด้วย `filebridge -version`

## build เอง

ต้องมี Go 1.21 ขึ้นไป (Go จะดาวน์โหลด toolchain รุ่นที่ `go.mod` ระบุให้เอง)

**Linux** (ชื่อแพ็กเกจของ Debian/Ubuntu):

```bash
sudo apt install golang-go build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev
make            # build/bin/filebridge
make deb        # build/filebridge_<version>_<arch>.deb
make test       # go vet + ชุดทดสอบ
make windows    # build/bin/filebridge.exe — cross-compile ได้ ไม่ต้องมี C compiler
```

**macOS** (ต้องมี Xcode command line tools): `make macos` จะสร้าง `build/FileBridge.app`
แบบ universal แล้วบีบเป็น zip

การทดสอบ FTP ต้องมีเซิร์ฟเวอร์จริง ให้ติดตั้ง `pyftpdlib` แล้วดูวิธีที่หัวไฟล์
`internal/transfer/ftp_test.go` ถ้าไม่มีจะข้ามการทดสอบส่วนนี้

### ออกรุ่นใหม่

แก้เลขใน `VERSION` แล้ว commit จากนั้น push tag ที่ตรงกัน

```bash
git tag v1.0.0 && git push origin v1.0.0
```

`.github/workflows/release.yml` จะ build แพ็กเกจ .deb (amd64, arm64), tarball สำหรับ Linux,
zip สำหรับ Windows และแอป macOS แล้วเผยแพร่เป็น GitHub release พร้อม checksum

## สัญญาอนุญาต

[MIT](LICENSE)
