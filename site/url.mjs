export const site = new URL('https://gateway.qumine.io/');

// The quickstart is the documentation index. The product homepage owns /.
export function docSlug(name) {
  return name === 'quickstart' ? 'docs' : 'docs/' + name;
}
