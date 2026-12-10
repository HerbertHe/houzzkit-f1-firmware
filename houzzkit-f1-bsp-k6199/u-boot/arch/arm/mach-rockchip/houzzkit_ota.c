// SPDX-License-Identifier: GPL-2.0+
#include <common.h>
#include <boot_rkimg.h>
#include <malloc.h>
#include <mmc.h>
#include <asm/unaligned.h>
#include <asm/io.h>
#include <asm/arch/boot_mode.h>
#include <u-boot/crc.h>
#include <dm.h>
#include <wdt.h>

#define F1_OTA_BLKSZ		512
#define F1_OTA_SECOND_SLOT	8
#define F1_OTA_CRC_OFFSET	508
#define F1_OTA_CONFIRMED	1
#define F1_OTA_TRIAL		4
#define F1_OTA_TRIAL_USED	5
#define F1_OTA_RESTORED		7

/* RK3568 TRM Part 1, CRU_GLB_RST_ST. Read without clearing the flags. */
#define F1_CRU_GLB_RST_ST	0xfdd200e0
#define F1_RST_WATCHDOG		(BIT(4) | BIT(5))
#define F1_RST_THERMAL		(BIT(2) | BIT(3))
#define F1_RST_GLOBAL		(BIT(0) | BIT(1))

static u64 f1_ota_sequence;

void houzzkit_ota_log_reset_status(void)
{
	u32 status = readl((void *)F1_CRU_GLB_RST_ST);

	printf("F1 reset: CRU_GLB_RST_ST=0x%08x watchdog=%u thermal=%u global=%u\n",
	       status, (unsigned int)!!(status & F1_RST_WATCHDOG),
	       (unsigned int)!!(status & F1_RST_THERMAL),
	       (unsigned int)!!(status & F1_RST_GLOBAL));
}

void houzzkit_ota_bootcmd(bool recovery)
{
	disk_partition_t boot, root;
	struct blk_desc *desc = rockchip_get_bootdev();
	char command[256];
	int index;

	if (!desc) {
		puts("F1 boot: boot device unavailable\n");
		return;
	}
	if (part_get_info_by_name_strict(desc, "rootfs", &root) < 0 &&
	    part_get_info_by_name_strict(desc, "rootfs:grow", &root) < 0) {
		puts("F1 boot: rootfs partition not found\n");
		return;
	}
	if (strcmp(root.uuid, "614e0000-0000-4b53-8000-1d28000054aa")) {
		puts("F1 boot: rootfs PARTUUID does not match directory OTA\n");
		return;
	}
	if (recovery || !f1_ota_sequence) {
		const char *mode = env_get("reboot_mode");
		bool key = mode && !strcmp(mode, "recovery-key");

		env_set("reboot_mode", "recovery");
		printf("F1 boot: loading Recovery FIT (manual=%u)\n", (unsigned int)key);
		if (key)
			env_set("bootcmd", "setenv bootargs ${bootargs} houzzkit.web-recovery=1; boot_fit; download");
		else
			env_set("bootcmd", "boot_fit; download");
		return;
	}
	index = part_get_info_by_name_strict(desc, "boot", &boot);
	if (index < 0)
		index = part_get_info_by_name_strict(desc, "boot:bootable", &boot);
	if (index < 0) {
		puts("F1 boot: boot partition missing, entering USB download\n");
		env_set("bootcmd", "download");
		return;
	}
	printf("F1 boot: mmc %x:%x deployment=%llu, loading extlinux.conf\n",
	       desc->devnum, index, (unsigned long long)f1_ota_sequence);
	snprintf(command, sizeof(command),
		 "sysboot mmc %x:%x any ${pxefile_addr_r} /deployments/%llu/extlinux.conf; echo F1 boot: sysboot returned; setenv reboot_mode recovery; boot_fit; download",
		 desc->devnum, index, (unsigned long long)f1_ota_sequence);
	env_set("bootcmd", command);
}

static bool f1_ota_record_valid(const u8 *record)
{
	u32 phase = get_unaligned_le32(record + 16);

	return !memcmp(record, "F1OTACTL", 8) &&
	       get_unaligned_le32(record + 8) == 1 &&
	       get_unaligned_le32(record + 12) != 0 &&
	       get_unaligned_le64(record + 24) != 0 &&
	       phase >= F1_OTA_CONFIRMED && phase <= F1_OTA_RESTORED &&
	       get_unaligned_le32(record + F1_OTA_CRC_OFFSET) ==
	       crc32(0, record, F1_OTA_CRC_OFFSET);
}

static int f1_trial_watchdog(bool armed)
{
	struct udevice *device;
	int ret = uclass_get_device(UCLASS_WDT, 0, &device);

	if (ret)
		return ret;
	return armed ? wdt_start(device, 30000, 0) : wdt_stop(device);
}

static int f1_ota_select(struct blk_desc *desc, struct mmc *mmc,
			 const disk_partition_t *part)
{
	u8 *records[2], *current, *verify;
	u32 older, newer, phase;
	lbaint_t destination;
	int selected = BOOT_MODE_RECOVERY;
	int watchdog_err;
	const char *reason = "allocate boot control buffers";
	int slot;

	records[0] = memalign(ARCH_DMA_MINALIGN, F1_OTA_BLKSZ);
	records[1] = memalign(ARCH_DMA_MINALIGN, F1_OTA_BLKSZ);
	verify = memalign(ARCH_DMA_MINALIGN, F1_OTA_BLKSZ);
	if (!records[0] || !records[1] || !verify)
		goto out;
	reason = "read boot control slots";
	if (blk_dread(desc, part->start, 1, records[0]) != 1 ||
	    blk_dread(desc, part->start + F1_OTA_SECOND_SLOT, 1, records[1]) != 1)
		goto out;
	reason = "validate boot control slot CRC and fields";
	if (!f1_ota_record_valid(records[0]) || !f1_ota_record_valid(records[1]))
		goto out;

	older = get_unaligned_le32(records[0] + 12);
	newer = get_unaligned_le32(records[1] + 12);
	slot = newer > older;
	reason = "compare boot control generations";
	if (older == newer) {
		if (memcmp(records[0], records[1], F1_OTA_BLKSZ))
			goto out;
	} else if ((slot ? newer - older : older - newer) != 1) {
		goto out;
	}
	current = records[slot];
	phase = get_unaligned_le32(current + 16);
	printf("F1 boot: control phase=%u, generation=%u\n", phase, get_unaligned_le32(current + 12));
	if (phase == F1_OTA_CONFIRMED || phase == F1_OTA_RESTORED) {
		f1_ota_sequence = get_unaligned_le64(current + 24);
		selected = BOOT_MODE_NORMAL;
		goto out;
	}
	reason = "control phase requires Recovery";
	if (phase != F1_OTA_TRIAL)
		goto out;

	/* Consume the only trial before allowing a normal boot. A failed
	 * write, cache check, or read-back keeps the boot in Recovery.
	 */
	reason = "validate trial generation and MMC cache state";
	newer = get_unaligned_le32(current + 12);
	if (newer == (u32)~0U || !mmc_ota_cache_disabled(mmc))
		goto out;
	put_unaligned_le32(newer + 1, current + 12);
	put_unaligned_le32(F1_OTA_TRIAL_USED, current + 16);
	put_unaligned_le32(crc32(0, current, F1_OTA_CRC_OFFSET),
			   current + F1_OTA_CRC_OFFSET);
	destination = part->start + (slot ? 0 : F1_OTA_SECOND_SLOT);
	reason = "write trial-used control slot";
	if (blk_dwrite(desc, destination, 1, current) != 1)
		goto out;
	blkcache_invalidate(desc->if_type, desc->devnum);
	reason = "verify trial-used control slot";
	if (blk_dread(desc, destination, 1, verify) != 1 ||
	    memcmp(current, verify, F1_OTA_BLKSZ))
		goto out;
	reason = "arm trial watchdog";
	watchdog_err = f1_trial_watchdog(true);
	if (watchdog_err) {
		printf("F1 boot: could not arm trial watchdog: %d\n", watchdog_err);
		goto out;
	}
	f1_ota_sequence = get_unaligned_le64(current + 32);
	selected = BOOT_MODE_NORMAL;
out:
	if (selected == BOOT_MODE_RECOVERY) {
		printf("F1 boot: Recovery selected at stage: %s\n", reason);
		watchdog_err = f1_trial_watchdog(false);
		if (watchdog_err)
			printf("F1 boot: could not stop trial watchdog: %d\n", watchdog_err);
	}
	free(verify);
	free(records[1]);
	free(records[0]);
	return selected;
}

/* This selector is compiled only into the dedicated OTA profile. Recovery
 * handles missing geometry and records without permitting a normal boot.
 */
int houzzkit_ota_boot_mode(void)
{
	static int mode = -EAGAIN;
	struct blk_desc *desc;
	struct mmc *mmc;
	disk_partition_t part;

	if (mode != -EAGAIN)
		return mode;
	desc = rockchip_get_bootdev();
	if (!desc || desc->if_type != IF_TYPE_MMC || desc->hwpart ||
	    desc->part_type != PART_TYPE_EFI ||
	    part_get_info_by_name_strict(desc, "ota-control", &part) < 0) {
		puts("F1 boot: eMMC GPT or ota-control unavailable\n");
		return mode = BOOT_MODE_RECOVERY;
	}

	mmc = find_mmc_device(desc->devnum);
	if (!mmc || !IS_MMC(mmc) || desc->blksz != F1_OTA_BLKSZ ||
	    part.size <= F1_OTA_SECOND_SLOT ||
	    part.start >= desc->lba || part.size > desc->lba - part.start) {
		puts("F1 boot: invalid eMMC or ota-control geometry\n");
		return mode = BOOT_MODE_RECOVERY;
	}

	mode = f1_ota_select(desc, mmc, &part);
	return mode;
}
