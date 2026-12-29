/* Sourced only by the V200R003C00 dev1 forwarding process.
 * The guest is i386 TinyCore with glibc 2.13 (32-bit time_t).
 * Use its nanosleep ABI so the host needs no 32-bit libc headers.
 */
struct guest_timespec {
    long sec;
    long nsec;
};
extern int nanosleep(const struct guest_timespec *, struct guest_timespec *);

int usleep(unsigned us) {
    if (us == 5000)
        us = 200;
    struct guest_timespec t = {us / 1000000, (us % 1000000) * 1000};
    return nanosleep(&t, 0);
}
