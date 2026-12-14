"""Public API for container image layer rules."""

load("//img/private:file_metadata.bzl", _file_metadata = "file_metadata")
load("//img/private:format_config.bzl", _cpio_config = "cpio_config", _erofs_config = "erofs_config", _ext4_config = "ext4_config", _fat32_config = "fat32_config", _iso9660_boot_entry = "iso9660_boot_entry", _iso9660_config = "iso9660_config", _zip_config = "zip_config")
load("//img/private:layer.bzl", _image_layer = "image_layer")
load("//img/private:layer_from_binary.bzl", _layer_from_binary = "layer_from_binary")
load("//img/private:layer_from_file.bzl", _layer_from_file = "layer_from_file")
load("//img/private:layer_from_tar.bzl", _layer_from_tar = "layer_from_tar", _layer_from_zip = "layer_from_zip")

image_layer = _image_layer
layer_from_binary = _layer_from_binary
layer_from_file = _layer_from_file
layer_from_tar = _layer_from_tar
layer_from_zip = _layer_from_zip
zip_config = _zip_config
file_metadata = _file_metadata
cpio_config = _cpio_config
ext4_config = _ext4_config
fat32_config = _fat32_config
iso9660_config = _iso9660_config
iso9660_boot_entry = _iso9660_boot_entry
erofs_config = _erofs_config
