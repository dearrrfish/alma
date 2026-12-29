"""Point the bundled Bun's DT_VERDEF at the section moved by patchelf."""

import sys

from elftools.elf.elffile import ELFFile

with open(sys.argv[1], "r+b") as binary:
    elf = ELFFile(binary)
    dynamic = elf.get_section_by_name(".dynamic")
    address = elf.get_section_by_name(".gnu.version_d")["sh_addr"]
    for index, tag in enumerate(dynamic.iter_tags()):
        if tag.entry.d_tag == "DT_VERDEF":
            if tag.entry.d_ptr != address:
                # Replace only the pointer, preserving the tag and all other entries.
                offset = dynamic["sh_offset"] + index * dynamic["sh_entsize"]
                binary.seek(offset + elf.structs.Elf_addr.sizeof())
                binary.write(elf.structs.Elf_addr.build(address))
            break
    else:
        sys.exit("Bun no longer has DT_VERDEF; review the patchelf workaround")
