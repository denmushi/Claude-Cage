/*
 * Controlled regression for the Intel Mac HVF mapping lifecycle (#1423).
 *
 * scripts/test-intel-hvf-mapping.sh copies these definitions out of a
 * QEMU 11.1.3 tree with patches/qemu-intel-macos applied and compiles them
 * here unchanged: struct MemoryRegionSection (memory.h), struct FlatRange
 * and section_from_flat_range() (memory.c), hvf_set_phys_mem()
 * (hvf-all.c). The QEMU and Hypervisor.framework calls they make are
 * stubbed. The fake hypervisor accepts hv_vm_unmap() only for a range it
 * mapped and hv_vm_map() only over unmapped memory; assert_hvf_ok() counts
 * a failure instead of aborting. No hypervisor is used, no guest runs.
 *
 * Listener calls follow address_space_update_topology_pass(): region_del
 * for each old flat range, then region_add for each new one, every call
 * with section_from_flat_range() of its own flat range.
 */
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>

typedef uint64_t hwaddr;
typedef uint64_t Int128;
typedef struct FlatView FlatView;
typedef struct FlatRange FlatRange;
typedef struct MemoryRegionSection MemoryRegionSection;
typedef struct AddrRange {
    Int128 start;
    Int128 size;
} AddrRange;

typedef struct MemoryRegion {
    bool ram;
    bool readonly;
    bool rom_device;
    bool romd_mode;     /* the current state, which the listener may not use */
} MemoryRegion;

static uint64_t int128_get64(Int128 a)
{
    return a;
}

static bool memory_region_is_ram(MemoryRegion *mr)
{
    return mr->ram;
}

static unsigned char guest_memory[64];

static void *memory_region_get_ram_ptr(MemoryRegion *mr)
{
    (void)mr;
    return guest_memory;
}

static uint64_t qemu_real_host_page_size(void)
{
    return 4096;
}

#define QEMU_IS_ALIGNED(n, m) (((n) % (m)) == 0)

typedef int hv_return_t;
typedef uint64_t hv_memory_flags_t;
#define HV_SUCCESS 0
#define FAKE_HV_ERROR 1
#define HV_MEMORY_READ (1u << 0)
#define HV_MEMORY_WRITE (1u << 1)
#define HV_MEMORY_EXEC (1u << 2)
#define trace_hvf_vm_map(...) ((void)0)
#define trace_hvf_vm_unmap(...) ((void)0)

static unsigned hv_failures;
#define assert_hvf_ok(ret) ((ret) == HV_SUCCESS ? (void)0 : (void)hv_failures++)

#define MAX_MAPPINGS 16
static struct {
    uint64_t gpa, size;
    hv_memory_flags_t flags;
} mappings[MAX_MAPPINGS];
static unsigned nr_mappings, map_calls, unmap_calls;

static hv_return_t hv_vm_map(void *mem, uint64_t gpa, size_t size,
                             hv_memory_flags_t flags)
{
    (void)mem;
    map_calls++;
    for (unsigned i = 0; i < nr_mappings; i++) {
        if (gpa < mappings[i].gpa + mappings[i].size &&
            mappings[i].gpa < gpa + size) {
            return FAKE_HV_ERROR;
        }
    }
    if (nr_mappings == MAX_MAPPINGS) {
        return FAKE_HV_ERROR;
    }
    mappings[nr_mappings].gpa = gpa;
    mappings[nr_mappings].size = size;
    mappings[nr_mappings].flags = flags;
    nr_mappings++;
    return HV_SUCCESS;
}

static hv_return_t hv_vm_unmap(uint64_t gpa, size_t size)
{
    unmap_calls++;
    for (unsigned i = 0; i < nr_mappings; i++) {
        if (mappings[i].gpa == gpa && mappings[i].size == size) {
            mappings[i] = mappings[--nr_mappings];
            return HV_SUCCESS;
        }
    }
    return FAKE_HV_ERROR;
}

#include "memory-region-section.inc"
#include "flat-range.inc"
#include "section-from-flat-range.inc"
#include "hvf-set-phys-mem.inc"

static unsigned checks, failures;

#define EXPECT(cond) do {                                                   \
        checks++;                                                           \
        if (!(cond)) {                                                      \
            failures++;                                                     \
            fprintf(stderr, "%s:%d: %s: expected %s\n", __FILE__, __LINE__, \
                    __func__, #cond);                                       \
        }                                                                   \
    } while (0)

#define PAGE UINT64_C(4096)
#define MiB (UINT64_C(1) << 20)
#define GiB (UINT64_C(1) << 30)
#define RWX (HV_MEMORY_READ | HV_MEMORY_WRITE | HV_MEMORY_EXEC)
#define RX (HV_MEMORY_READ | HV_MEMORY_EXEC)

static void reset(void)
{
    nr_mappings = map_calls = unmap_calls = hv_failures = 0;
}

/* A flat range as render_memory_region() snapshots it. */
static FlatRange flat(MemoryRegion *mr, uint64_t gpa, uint64_t size)
{
    FlatRange fr = {
        .mr = mr,
        .addr = { .start = gpa, .size = size },
        .romd_mode = mr->romd_mode,
        .readonly = mr->readonly,
    };
    return fr;
}

static void region_add(FlatRange *fr)
{
    MemoryRegionSection section = section_from_flat_range(fr, NULL);

    hvf_set_phys_mem(&section, true);
}

static void region_del(FlatRange *fr)
{
    MemoryRegionSection section = section_from_flat_range(fr, NULL);

    hvf_set_phys_mem(&section, false);
}

static bool mapped(uint64_t gpa, uint64_t size, hv_memory_flags_t flags)
{
    for (unsigned i = 0; i < nr_mappings; i++) {
        if (mappings[i].gpa == gpa && mappings[i].size == size) {
            return mappings[i].flags == flags;
        }
    }
    return false;
}

static void test_section_carries_the_romd_snapshot(void)
{
    MemoryRegion flash = { .rom_device = true, .romd_mode = true };
    FlatRange fr = flat(&flash, 4 * GiB - 4 * MiB, 4 * MiB);
    MemoryRegionSection section;

    flash.romd_mode = false;
    section = section_from_flat_range(&fr, NULL);
    EXPECT(section.romd_mode);
    EXPECT(section.mr == &flash && section.offset_within_address_space == fr.addr.start);
}

static void test_firmware_flash_leaves_and_reenters_romd(void)
{
    MemoryRegion ram = { .ram = true };
    MemoryRegion flash = { .rom_device = true, .romd_mode = true };
    FlatRange low = flat(&ram, 0, 2 * GiB);
    FlatRange romd = flat(&flash, 4 * GiB - 4 * MiB, 4 * MiB);

    reset();
    region_add(&low);
    region_add(&romd);
    EXPECT(map_calls == 2 && mapped(low.addr.start, low.addr.size, RWX));
    EXPECT(mapped(romd.addr.start, romd.addr.size, RX));
    for (int cycle = 0; cycle < 3; cycle++) {
        FlatRange trapping;

        /* memory_region_rom_device_set_romd(flash, false) */
        flash.romd_mode = false;
        trapping = flat(&flash, romd.addr.start, romd.addr.size);
        region_del(&romd);
        region_add(&trapping);
        EXPECT(unmap_calls == (unsigned)cycle + 1 && nr_mappings == 1);

        /* memory_region_rom_device_set_romd(flash, true) */
        flash.romd_mode = true;
        romd = flat(&flash, romd.addr.start, romd.addr.size);
        region_del(&trapping);
        region_add(&romd);
        EXPECT(unmap_calls == (unsigned)cycle + 1 && map_calls == (unsigned)cycle + 3);
        EXPECT(mapped(romd.addr.start, romd.addr.size, RX));
    }
    EXPECT(hv_failures == 0);
}

static void test_overlay_splits_and_rejoins_ram(void)
{
    MemoryRegion ram = { .ram = true };
    MemoryRegion mmio = { .ram = false };
    MemoryRegion rom = { .rom_device = true, .romd_mode = false };
    FlatRange whole = flat(&ram, 0, 4 * MiB);
    FlatRange low = flat(&ram, 0, 1 * MiB);
    FlatRange hole = flat(&mmio, 1 * MiB, 1 * MiB);
    FlatRange trap = flat(&rom, 1 * MiB, 1 * MiB);
    FlatRange high = flat(&ram, 2 * MiB, 2 * MiB);

    reset();
    region_add(&whole);
    region_del(&whole);         /* the range shrinks: old one goes first */
    region_add(&low);
    region_add(&hole);
    region_add(&high);
    EXPECT(map_calls == 3 && unmap_calls == 1 && nr_mappings == 2);
    region_del(&low);
    region_del(&hole);
    region_del(&high);
    region_add(&whole);
    EXPECT(map_calls == 4 && unmap_calls == 3 && nr_mappings == 1);

    region_del(&whole);
    region_add(&low);
    region_add(&trap);          /* a ROM device outside romd mode traps */
    region_add(&high);
    rom.romd_mode = true;       /* the region changes; its flat range did not */
    region_del(&low);
    region_del(&trap);
    region_del(&high);
    region_add(&whole);
    EXPECT(map_calls == 7 && unmap_calls == 6 && nr_mappings == 1);
    EXPECT(mapped(0, 4 * MiB, RWX) && hv_failures == 0);
}

static void test_sections_that_are_never_mapped(void)
{
    MemoryRegion ram = { .ram = true };
    MemoryRegion mmio = { .ram = false };
    MemoryRegion readonly_mmio = { .readonly = true };
    FlatRange ranges[] = {
        flat(&ram, 0xc0800, PAGE),          /* start not page aligned */
        flat(&ram, 0xd0000, PAGE / 2),      /* size not page aligned */
        flat(&ram, 0xe0000, 0),             /* empty */
        flat(&mmio, 0xfee00000, PAGE),
        flat(&readonly_mmio, 0xfed00000, PAGE),
    };

    reset();
    for (size_t i = 0; i < sizeof(ranges) / sizeof(ranges[0]); i++) {
        region_add(&ranges[i]);
        region_del(&ranges[i]);
    }
    EXPECT(map_calls == 0 && unmap_calls == 0 && hv_failures == 0);
}

static void test_listener_register_unregister_and_flags(void)
{
    MemoryRegion ram = { .ram = true };
    MemoryRegion rom = { .ram = true, .readonly = true };
    MemoryRegion flash = { .rom_device = true, .romd_mode = true };
    FlatRange view[] = {
        flat(&ram, 0, 1 * GiB),
        flat(&rom, 0xfffc0000 - 64 * MiB, 256 * 1024),
        flat(&flash, 4 * GiB - 4 * MiB, 4 * MiB),
    };
    size_t n = sizeof(view) / sizeof(view[0]);

    reset();
    for (size_t i = 0; i < n; i++) {
        region_add(&view[i]);           /* listener_add_address_space() */
    }
    EXPECT(mapped(view[0].addr.start, view[0].addr.size, RWX));
    EXPECT(mapped(view[1].addr.start, view[1].addr.size, RX));
    EXPECT(mapped(view[2].addr.start, view[2].addr.size, RX));
    for (size_t i = 0; i < n; i++) {
        region_del(&view[i]);           /* listener_del_address_space() */
    }
    EXPECT(map_calls == 3 && unmap_calls == 3 && nr_mappings == 0);
    EXPECT(hv_failures == 0);
}

static void test_hypervisor_errors_still_reach_assert(void)
{
    MemoryRegion ram = { .ram = true };
    FlatRange a = flat(&ram, 64 * MiB, 2 * MiB);
    FlatRange overlapping = flat(&ram, 65 * MiB, 2 * MiB);

    reset();
    region_add(&a);
    region_add(&overlapping);           /* mapping over a live mapping */
    EXPECT(hv_failures == 1);
    region_del(&a);
    region_del(&a);                     /* unmapping a mapped section twice */
    EXPECT(hv_failures == 2 && unmap_calls == 2);
}

int main(void)
{
    test_section_carries_the_romd_snapshot();
    test_firmware_flash_leaves_and_reenters_romd();
    test_overlay_splits_and_rejoins_ram();
    test_sections_that_are_never_mapped();
    test_listener_register_unregister_and_flags();
    test_hypervisor_errors_still_reach_assert();
    if (failures) {
        fprintf(stderr, "HVF mapping lifecycle: %u of %u checks failed\n",
                failures, checks);
        return 1;
    }
    printf("HVF mapping lifecycle: %u checks passed\n", checks);
    return 0;
}
