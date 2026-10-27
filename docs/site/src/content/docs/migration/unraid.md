---
title: "From Unraid"
description: "Bring shares, containers and virtual machines over from an Unraid server."
---

Racksail's own Unraid source, which reads an Unraid server's flash drive for its shares, Docker templates, VMs and users, isn't part of this release. What an Unraid server keeps comes over today with the modules that take its parts in, one after another.

## The array and the pools

Move the array's and the pools' disks into this server and open **Storage → Pools → Take in disks**, as [Storage](../../modules/storage/#taking-in-existing-disks) explains. The array's data disks keep their files and become a parity pool, mounted read-only until you make it writable, which builds the parity anew; encrypted disks open with the key Unraid kept, and disks Unraid formatted with ZFS are taken in as well.

## Shares

Make the shares on the pool with the [Shares](../../modules/shares/) module, each at the directory Unraid's share was, such as `media` on the array. Their files stay where they are.

## Virtual machines

[Virtual machines → Import](../../modules/vms/#importing-from-unraid-and-libvirt) takes each VM's libvirt definition, which Unraid shows in the VM's XML view, with its disk images on the taken-in pool.

## Containers

Make each container again with the [Containers](../../modules/containers/) module, from the same image, with its `appdata` directory on the pool mounted where the Docker template mounted it.
