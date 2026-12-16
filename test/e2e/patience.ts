/**
 * How many times as long as usual the tests wait for the panel. The QEMU
 * harness says so for an emulated machine, which takes many times as long
 * over everything.
 */
export const patience = Number(process.env.RACKSAIL_E2E_PATIENCE || 1);
